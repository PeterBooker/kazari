// Package publisher exchanges a CI job's OIDC token for a short-lived API key of the member a repository's
// trusted publisher acts as, restricted to the publisher's slugs; the member's role, quota, audit log and
// revoking apply as to any key.
package publisher

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/db"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/user"
)

const (
	GitHubIssuer = "https://token.actions.githubusercontent.com"
	GitLabIssuer = "https://gitlab.com"
)

// Long enough for a build, gone soon after.
const (
	DefaultTTL = time.Hour
	MinTTL     = 5 * time.Minute
	MaxTTL     = 24 * time.Hour
)

// maxTokenBytes bounds a job's token; those of the hosted services are a few kilobytes.
const maxTokenBytes = 16 << 10

const (
	requestTimeout = 10 * time.Second
	maxIssuerBytes = 1 << 20
)

const maxRemembered = 20_000

// maxConditionBytes is the longest name either host gives an environment.
const maxConditionBytes = 255

var (
	ErrNotFound = errcode.Shown(errcode.NotFound, "publisher: not found", "publisher not found")
	ErrInvalid  = errcode.Text(errcode.InvalidArgument, "publisher: invalid publisher")
	ErrExists   = errcode.Text(errcode.InvalidArgument, "publisher: the repository already has a publisher with these conditions")
	// ErrRefused is a token that gets no key: unsigned, expired, wrong audience, unnamed repository or a job no
	// publisher's conditions admit.
	ErrRefused = errcode.Text(errcode.Unauthorized, "publisher: the token was refused")
	// ErrIssuerDown is an issuer that gave no signing keys. Its answer goes to the log, never to the caller.
	ErrIssuerDown = errcode.Shown(errcode.FetchFailed, "publisher: the token's issuer did not answer",
		"the token's issuer did not answer; try again in a moment")
)

type Publisher struct {
	ID     int64
	Issuer string
	// Repository is compared without regard to case, as both hosts do.
	Repository string
	// RepositoryID is "" until a job first gets a key. A name can pass to someone else; the id cannot.
	RepositoryID string
	Handle       string
	// Ref is the ref a job must run on: a full ref, or a prefix of one ending in *. "" admits any ref.
	Ref string
	// Environment is the environment a job must run in, to the letter. "" admits a job in any or none.
	Environment string
	// Never empty.
	Slugs      []string
	Scopes     []string
	TTL        time.Duration
	CreatedBy  string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// Keys revokes the key a later exchange of the same token replaces. user.Service implements it.
type Keys interface {
	IssueKey(ctx context.Context, req user.IssueKeyRequest) (*user.APIKey, string, error)
	RevokeKey(ctx context.Context, ref user.KeyRef) error
}

type Options struct {
	// Audience is the instance's API address, so a token made for another service gets no key.
	Audience string
	// HTTPClient nil gives each request ten seconds.
	HTTPClient *http.Client
	// MaxKeyTTL is the longest any key lasts; 0 is no limit.
	MaxKeyTTL time.Duration
	Logger    *slog.Logger // nil uses slog.Default()
	Now       func() time.Time
}

type Service struct {
	store *store
	keys  Keys
	audit audit.Recorder
	opts  Options

	log *slog.Logger
	// failures counts issuer requests that got no answer or a refusal.
	client   *http.Client
	failures atomic.Int64

	mu sync.Mutex
	// verifiers has one per issuer; discovery runs once for each.
	verifiers map[string]*gooidc.IDTokenVerifier
	issued    map[[sha256.Size]byte]issuedKey
}

type issuedKey struct {
	handle, prefix string
	until          time.Time
}

func New(d *db.DB, keys Keys, rec audit.Recorder, opts Options) *Service {
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: requestTimeout}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	s := &Service{store: &store{db: d}, keys: keys, audit: rec, opts: opts, log: opts.Logger,
		verifiers: map[string]*gooidc.IDTokenVerifier{}, issued: map[[sha256.Size]byte]issuedKey{}}
	base := opts.HTTPClient.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client := *opts.HTTPClient
	client.Transport = watched{base: base, failures: &s.failures}
	s.client = &client
	return s
}

// watched counts issuer requests that got no answer or a refusal, which tells a token failing for want of
// the issuer's keys from a forged one, and bounds what is read of an answer.
type watched struct {
	base     http.RoundTripper
	failures *atomic.Int64
}

func (w watched) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := w.base.RoundTrip(r)
	if err != nil {
		w.failures.Add(1)
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		w.failures.Add(1)
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, maxIssuerBytes), resp.Body}
	return resp, nil
}

func (s *Service) Audience() string { return s.opts.Audience }

type AddRequest struct {
	// Issuer is an https address, or "github" or "gitlab".
	Issuer     string
	Repository string
	// Ref and Environment are optional conditions on the job, as on Publisher.
	Ref         string
	Environment string
	Handle      string
	Slugs       []string
	// Scopes default to read and write.
	Scopes []string
	// TTL defaults to DefaultTTL.
	TTL time.Duration
}

// Add registers a publisher. ErrInvalid, ErrExists, user.ErrNotFound.
func (s *Service) Add(ctx context.Context, req AddRequest) (*Publisher, error) {
	issuer, err := cleanIssuer(req.Issuer)
	if err != nil {
		return nil, err
	}
	repo := strings.Trim(strings.TrimSpace(req.Repository), "/")
	if !validRepository(repo) {
		return nil, fmt.Errorf("%w: the repository %q must be an owner and a name, such as acme/site", ErrInvalid, req.Repository)
	}
	ref, err := cleanRef(req.Ref)
	if err != nil {
		return nil, err
	}
	env, err := cleanEnvironment(req.Environment)
	if err != nil {
		return nil, err
	}
	var slugs []string
	for _, p := range req.Slugs {
		if p = strings.TrimSpace(p); p != "" && !slices.Contains(slugs, p) {
			slugs = append(slugs, p)
		}
	}
	// Without a pattern a job's key would reach every page of the member.
	if len(slugs) == 0 {
		return nil, fmt.Errorf("%w: name the slugs its jobs may publish, such as site-pr-*", ErrInvalid)
	}
	if err := artifact.ValidateSlugPatterns(slugs); err != nil {
		if ae, ok := errors.AsType[*artifact.Error](err); ok {
			return nil, fmt.Errorf("%w: slugs: %s", ErrInvalid, ae.Message)
		}
		return nil, fmt.Errorf("%w: slugs: %w", ErrInvalid, err)
	}
	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = []string{auth.ScopeRead, auth.ScopeWrite}
	}
	for _, sc := range scopes {
		if !slices.Contains(auth.MemberScopes, sc) {
			return nil, fmt.Errorf("%w: a job's key may hold %s, not %q", ErrInvalid, strings.Join(auth.MemberScopes, ", "), sc)
		}
	}
	ttl := req.TTL
	if ttl == 0 {
		ttl = DefaultTTL
		if limit := s.opts.MaxKeyTTL; limit > 0 && ttl > limit {
			ttl = limit
		}
	} else if ttl < MinTTL || ttl > MaxTTL {
		return nil, fmt.Errorf("%w: a job's key lasts from %s to %s", ErrInvalid, FormatTTL(MinTTL), FormatTTL(MaxTTL))
	}
	if limit := s.opts.MaxKeyTTL; limit > 0 && ttl > limit {
		return nil, fmt.Errorf("%w: no key of this instance lasts longer than %s (auth.tokens.max_key_ttl)", ErrInvalid, FormatTTL(limit))
	}
	p := &Publisher{
		Issuer: issuer, Repository: repo, Handle: strings.TrimSpace(req.Handle), Ref: ref, Environment: env, Slugs: slugs,
		Scopes: intersect(auth.MemberScopes, scopes), TTL: ttl, CreatedBy: actor(ctx), CreatedAt: s.opts.Now(),
	}
	if err := s.store.CreatePublisher(ctx, p); err != nil {
		return nil, err
	}
	s.record(ctx, audit.PublisherCreate, p)
	return p, nil
}

func (s *Service) List(ctx context.Context) ([]Publisher, error) {
	return s.store.ListPublishers(ctx)
}

// Remove leaves the keys its jobs hold until they expire. ErrNotFound.
func (s *Service) Remove(ctx context.Context, id int64) error {
	all, err := s.store.ListPublishers(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(p Publisher) bool { return p.ID == id })
	if i < 0 {
		return ErrNotFound
	}
	if err := s.store.DeletePublisher(ctx, id); err != nil {
		return err
	}
	s.record(ctx, audit.PublisherDelete, &all[i])
	return nil
}

type claims struct {
	Repository   string `json:"repository"`
	RepositoryID id     `json:"repository_id"`
	RunID        id     `json:"run_id"`
	ProjectPath  string `json:"project_path"`
	ProjectID    id     `json:"project_id"`
	PipelineID   id     `json:"pipeline_id"`
	Ref          string `json:"ref"`
	RefPath      string `json:"ref_path"`
	SHA          string `json:"sha"`
	Environment  string `json:"environment"`
}

// id is a claim one CI writes as a string and another as a number.
type id string

func (i *id) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*i = id(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return err
	}
	*i = id(n.String())
	return nil
}

func (c claims) repository() string {
	if c.Repository != "" {
		return c.Repository
	}
	return c.ProjectPath
}

func (c claims) repositoryID() string {
	if c.Repository != "" {
		return string(c.RepositoryID)
	}
	return string(c.ProjectID)
}

// fullRef is what a publisher's ref is matched to: GitHub's ref is a full ref, GitLab's a branch or tag name
// beside the full ref_path.
func (c claims) fullRef() string {
	if c.RefPath != "" {
		return c.RefPath
	}
	return c.Ref
}

func (c claims) run() string {
	if c.RunID != "" {
		return string(c.RunID)
	}
	return string(c.PipelineID)
}

// Exchange gives the job holding token a key. The token must be signed by a named issuer, be for Audience,
// be in date and match a publisher's repository, its conditions and its first-seen id. A repeat replaces the
// earlier key.
// ErrRefused, ErrIssuerDown, and what user.Service.IssueKey returns.
func (s *Service) Exchange(ctx context.Context, token string) (*user.APIKey, string, error) {
	if len(token) > maxTokenBytes {
		return nil, "", fmt.Errorf("%w: it is longer than %d bytes", ErrRefused, maxTokenBytes)
	}
	// Claims are read before the signature check only to find whose keys check it and to say why it fails;
	// only issuers an admin named are asked for keys.
	unverified, ok := readUnverified(token)
	if !ok {
		return nil, "", fmt.Errorf("%w: it is not a signed token", ErrRefused)
	}
	issuer := unverified.Issuer
	trusted, err := s.store.TrustsIssuer(ctx, issuer)
	if err != nil {
		return nil, "", err
	}
	if !trusted {
		return nil, "", fmt.Errorf("%w: no publisher names its issuer", ErrRefused)
	}
	verifier, err := s.verifier(ctx, issuer)
	if err != nil {
		return nil, "", err
	}
	failed := s.failures.Load()
	verified, err := verifier.Verify(gooidc.ClientContext(ctx, s.client), token)
	if err != nil {
		if s.failures.Load() != failed {
			s.log.WarnContext(ctx, "publisher: an issuer did not give its signing keys", "issuer", issuer, "err", err)
			return nil, "", ErrIssuerDown
		}
		why := s.why(unverified)
		s.log.InfoContext(ctx, "publisher: token refused", "issuer", issuer, "why", why, "err", err)
		return nil, "", fmt.Errorf("%w: %s", ErrRefused, why)
	}
	var c claims
	if err := verified.Claims(&c); err != nil {
		return nil, "", fmt.Errorf("%w: its claims do not read", ErrRefused)
	}
	repo := c.repository()
	if repo == "" {
		return nil, "", fmt.Errorf("%w: it names no repository", ErrRefused)
	}
	all, err := s.store.FindPublishers(ctx, issuer, repo)
	if err != nil {
		return nil, "", err
	}
	if len(all) == 0 {
		s.log.InfoContext(ctx, "publisher: token refused", "issuer", issuer, "repository", repo, "why", "no publisher names the repository")
		return nil, "", fmt.Errorf("%w: no publisher names the repository %s", ErrRefused, repo)
	}
	ref := c.fullRef()
	p, ok := pick(all, ref, c.Environment)
	if !ok {
		s.log.InfoContext(ctx, "publisher: token refused", "issuer", issuer, "repository", repo, "ref", ref, "environment", c.Environment,
			"why", "no publisher's conditions match the job")
		return nil, "", fmt.Errorf("%w: no publisher of %s admits a job %s", ErrRefused, repo, describeJob(ref, c.Environment))
	}
	repoID := c.repositoryID()
	if p.RepositoryID != "" && repoID != p.RepositoryID {
		s.log.WarnContext(ctx, "publisher: token refused", "issuer", issuer, "repository", repo, "why", "the repository's id changed",
			"was", p.RepositoryID, "is", repoID)
		return nil, "", fmt.Errorf("%w: %s is not the repository this publisher first gave a key to (its id was %s and is %s); "+
			"an admin removes the publisher and adds it again to trust the new one", ErrRefused, repo, p.RepositoryID, repoID)
	}
	label := "CI " + p.Repository
	if run := c.run(); run != "" {
		label += " run " + run
	}
	ttl := p.TTL
	if limit := s.opts.MaxKeyTTL; limit > 0 && ttl > limit {
		ttl = limit
	}
	sum := sha256.Sum256([]byte(token))
	if !s.replace(ctx, sum) {
		return nil, "", fmt.Errorf("%w: too many jobs are getting keys; try again in a moment", ErrRefused)
	}
	k, key, err := s.keys.IssueKey(ctx, user.IssueKeyRequest{
		Handle: p.Handle, Label: label, Scopes: p.Scopes, Slugs: p.Slugs, ExpiresIn: ttl,
	})
	if err != nil {
		return nil, "", err
	}
	s.mu.Lock()
	s.issued[sum] = issuedKey{handle: p.Handle, prefix: k.Prefix, until: verified.Expiry}
	s.mu.Unlock()
	// The key is issued either way; these are for the list and the log.
	if err := s.store.UsePublisher(ctx, p.ID, s.opts.Now(), repoID); err != nil {
		s.log.WarnContext(ctx, "publisher: the use of a publisher was not written", "id", p.ID, "err", err)
	}
	if s.audit != nil {
		details := map[string]string{
			"id": strconv.FormatInt(p.ID, 10), "issuer": p.Issuer, "repository": p.Repository, "repository_id": repoID,
			"run": c.run(), "ref": c.Ref, "sha": c.SHA, "prefix": k.Prefix, "handle": p.Handle,
		}
		if c.Environment != "" {
			details["environment"] = c.Environment
		}
		s.writeAudit(ctx, audit.Event{At: s.opts.Now(), Actor: p.Handle, Action: audit.PublisherKey, Subject: p.Handle, Details: details})
	}
	return k, key, nil
}

// admits reports whether a job on ref in the environment env meets the publisher's conditions.
func (p *Publisher) admits(ref, env string) bool {
	if p.Environment != "" && env != p.Environment {
		return false
	}
	if p.Ref == "" {
		return true
	}
	if prefix, ok := strings.CutSuffix(p.Ref, "*"); ok {
		return strings.HasPrefix(ref, prefix)
	}
	return ref == p.Ref
}

// pick is the most specific publisher that admits the job, so that one repository's main-branch publisher
// is not shadowed by its publisher without conditions: an environment first, then an exact ref, then the
// longer pattern. The unique key leaves no two that tie.
func pick(all []Publisher, ref, env string) (*Publisher, bool) {
	var best *Publisher
	for i := range all {
		if all[i].admits(ref, env) && (best == nil || specificity(&all[i], best) > 0) {
			best = &all[i]
		}
	}
	return best, best != nil
}

func specificity(a, b *Publisher) int {
	exact := func(p *Publisher) bool { return p.Ref != "" && !strings.HasSuffix(p.Ref, "*") }
	return cmp.Or(
		compareBool(a.Environment != "", b.Environment != ""),
		compareBool(exact(a), exact(b)),
		cmp.Compare(len(a.Ref), len(b.Ref)),
	)
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func describeJob(ref, env string) string {
	on := "on no ref"
	if ref != "" {
		on = "on " + ref
	}
	if env == "" {
		return on + " without an environment"
	}
	return on + " in the environment " + env
}

func describeConditions(ref, env string) string {
	var s string
	if ref != "" {
		s += " for jobs on " + ref
	}
	if env != "" {
		s += " in the environment " + env
	}
	return s
}

// replace revokes the key this token got before and forgets expired tokens, so a token exchanged over and
// over holds one key. It reports false when too many tokens are remembered.
func (s *Service) replace(ctx context.Context, sum [sha256.Size]byte) bool {
	now := s.opts.Now()
	s.mu.Lock()
	for k, v := range s.issued {
		if !now.Before(v.until) {
			delete(s.issued, k)
		}
	}
	before, again := s.issued[sum]
	delete(s.issued, sum)
	full := len(s.issued) >= maxRemembered
	s.mu.Unlock()
	if again {
		// It may have expired or been revoked already.
		if err := s.keys.RevokeKey(ctx, user.KeyRef{Handle: before.handle, Prefix: before.prefix}); err != nil && !errors.Is(err, user.ErrKeyNotFound) {
			s.log.WarnContext(ctx, "publisher: the key a token got before was not revoked", "prefix", before.prefix, "err", err)
		}
	}
	return !full
}

// why describes a failed token from its own claims only: the caller learns nothing else.
func (s *Service) why(u unverified) string {
	switch {
	case u.Expiry != 0 && !s.opts.Now().Before(time.Unix(u.Expiry, 0)):
		return "it has expired"
	case !slices.Contains(u.Audience, s.opts.Audience):
		return "it was issued for another audience; a job asks its CI for a token with the audience " + s.opts.Audience
	}
	return "its signature does not verify"
}

func (s *Service) verifier(ctx context.Context, issuer string) (*gooidc.IDTokenVerifier, error) {
	s.mu.Lock()
	v := s.verifiers[issuer]
	s.mu.Unlock()
	if v != nil {
		return v, nil
	}
	// Detached from the request: the verifier fetches keys with this client for as long as it lives.
	provider, err := gooidc.NewProvider(gooidc.ClientContext(context.WithoutCancel(ctx), s.client), issuer)
	if err != nil {
		s.log.WarnContext(ctx, "publisher: an issuer's discovery failed", "issuer", issuer, "err", err)
		return nil, ErrIssuerDown
	}
	v = provider.Verifier(&gooidc.Config{ClientID: s.opts.Audience, Now: s.opts.Now})
	s.mu.Lock()
	s.verifiers[issuer] = v
	s.mu.Unlock()
	return v, nil
}

type unverified struct {
	Issuer   string   `json:"iss"`
	Audience audience `json:"aud"`
	Expiry   int64    `json:"exp"`
}

type audience []string

func (a *audience) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*a = audience{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

func readUnverified(token string) (unverified, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return unverified{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return unverified{}, false
	}
	var u unverified
	// A claim of an odd type leaves the rest readable.
	_ = json.Unmarshal(payload, &u)
	return u, u.Issuer != ""
}

func unverifiedIssuer(token string) (string, bool) {
	u, ok := readUnverified(token)
	return u.Issuer, ok
}

func cleanIssuer(in string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(in)) {
	case "github":
		return GitHubIssuer, nil
	case "gitlab":
		return GitLabIssuer, nil
	}
	// Kept as written: matched against the iss of tokens to the letter, a trailing slash included.
	issuer := strings.TrimSpace(in)
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: the issuer %q must be github, gitlab or an https address", ErrInvalid, in)
	}
	return issuer, nil
}

func cleanRef(in string) (string, error) {
	ref := strings.TrimSpace(in)
	if ref == "" {
		return "", nil
	}
	prefix, glob := strings.CutSuffix(ref, "*")
	if len(ref) > maxConditionBytes || !strings.HasPrefix(prefix, "refs/") ||
		strings.ContainsFunc(prefix, func(r rune) bool { return r == '*' || r <= ' ' || r == 0x7f }) {
		return "", fmt.Errorf("%w: the ref %q must be a full ref, such as refs/heads/main, or the start of one ending in *, such as refs/tags/v*",
			ErrInvalid, in)
	}
	if glob && prefix == "refs/" {
		return "", fmt.Errorf("%w: the ref %q matches every ref; leave it out instead", ErrInvalid, in)
	}
	return ref, nil
}

func cleanEnvironment(in string) (string, error) {
	env := strings.TrimSpace(in)
	if len(env) > maxConditionBytes || strings.ContainsFunc(env, func(r rune) bool { return r == '*' || unicode.IsControl(r) }) {
		return "", fmt.Errorf("%w: the environment %q must be the name of one environment, up to %d bytes", ErrInvalid, in, maxConditionBytes)
	}
	return env, nil
}

func validRepository(repo string) bool {
	if len(repo) > 255 || !strings.Contains(repo, "/") {
		return false
	}
	for seg := range strings.SplitSeq(repo, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return false
			}
		}
	}
	return true
}

// FormatTTL drops the zero units time.Duration ends in: 30m for 30m0s.
func FormatTTL(d time.Duration) string {
	s := d.String()
	if rest, ok := strings.CutSuffix(s, "m0s"); ok {
		s = rest + "m"
	}
	if rest, ok := strings.CutSuffix(s, "h0m"); ok {
		s = rest + "h"
	}
	return s
}

func intersect(order, set []string) []string {
	var out []string
	for _, s := range order {
		if slices.Contains(set, s) {
			out = append(out, s)
		}
	}
	return out
}

func actor(ctx context.Context) string {
	if p, ok := auth.FromContext(ctx); ok && p.Handle != "" {
		return p.Handle
	}
	return "admin"
}

func (s *Service) record(ctx context.Context, action string, p *Publisher) {
	if s.audit == nil {
		return
	}
	// Best-effort, as the other services record.
	details := map[string]string{
		"id": strconv.FormatInt(p.ID, 10), "issuer": p.Issuer, "repository": p.Repository, "handle": p.Handle,
		"slugs": strings.Join(p.Slugs, " "), "scopes": strings.Join(p.Scopes, " "), "ttl": FormatTTL(p.TTL),
	}
	if p.Ref != "" {
		details["ref"] = p.Ref
	}
	if p.Environment != "" {
		details["environment"] = p.Environment
	}
	s.writeAudit(ctx, audit.Event{At: s.opts.Now(), Actor: actor(ctx), Action: action, Subject: p.Handle, Details: details})
}

// A lost audit row must not fail the request.
func (s *Service) writeAudit(ctx context.Context, e audit.Event) {
	if err := s.audit.Record(ctx, e); err != nil {
		s.log.WarnContext(ctx, "publisher: audit", "action", e.Action, "err", err)
	}
}
