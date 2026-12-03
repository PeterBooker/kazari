// Package publisher lets a CI job publish without a stored key. An admin
// names a repository as a trusted publisher of some slugs; a job of that
// repository then exchanges the OIDC token its CI issues it for an API key
// that lasts the job. The key is an ordinary one of the member the publisher
// acts as, restricted to the publisher's slugs, so everything a key answers
// to holds for it: the member's role and quota, the audit log, revoking.
package publisher

import (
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

	gooidc "github.com/coreos/go-oidc/v3/oidc"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/user"
)

// The issuers of the hosted services, which Add also takes by name.
const (
	GitHubIssuer = "https://token.actions.githubusercontent.com"
	GitLabIssuer = "https://gitlab.com"
)

// A job's key lasts DefaultTTL unless its publisher says otherwise, between
// MinTTL and MaxTTL: long enough for a build, and gone soon after it.
const (
	DefaultTTL = time.Hour
	MinTTL     = 5 * time.Minute
	MaxTTL     = 24 * time.Hour
)

// maxTokenBytes bounds the token a job sends; those of the hosted services
// are a few kilobytes.
const maxTokenBytes = 16 << 10

// requestTimeout bounds each request to an issuer for its discovery document
// or signing keys, and maxIssuerBytes what is read of an answer.
const (
	requestTimeout = 10 * time.Second
	maxIssuerBytes = 1 << 20
)

// maxRemembered bounds the tokens whose keys are remembered, so that a
// second exchange of one replaces its key.
const maxRemembered = 20_000

var (
	ErrNotFound = errcode.Shown(errcode.NotFound, "publisher: not found", "publisher not found")
	ErrInvalid  = errcode.Text(errcode.InvalidArgument, "publisher: invalid publisher")
	// ErrExists is a second publisher for one repository of one issuer.
	ErrExists = errcode.Text(errcode.InvalidArgument, "publisher: the repository already has a publisher")
	// ErrRefused is a token that gets no key: unsigned, expired, for another
	// audience, or of a repository no publisher names.
	ErrRefused = errcode.Text(errcode.Unauthorized, "publisher: the token was refused")
	// ErrIssuerDown is an issuer that did not give its signing keys. What it
	// answered instead goes to the log, never to the caller, who is anyone.
	ErrIssuerDown = errcode.Shown(errcode.FetchFailed, "publisher: the token's issuer did not answer",
		"the token's issuer did not answer; try again in a moment")
)

// Publisher is a repository whose CI jobs get keys.
type Publisher struct {
	ID int64
	// Issuer is the address the CI signs its tokens as.
	Issuer string
	// Repository is the owner and name on GitHub, or the project's path on
	// GitLab. It is compared without regard to case, as both hosts do.
	Repository string
	// RepositoryID is the id the CI gave the repository when a job of it
	// first got a key, "" before that. A name can pass to someone else,
	// when its owner's account is deleted and taken again; the id cannot.
	RepositoryID string
	// Handle is the member a job's key belongs to.
	Handle string
	// Slugs are the patterns a job's key is restricted to; never empty.
	Slugs  []string
	Scopes []string
	// TTL is how long a job's key lasts.
	TTL        time.Duration
	CreatedBy  string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// Store keeps publishers. Each method owns its transaction.
type Store interface {
	// CreatePublisher inserts p and sets its ID. ErrExists for an issuer
	// and repository that have one, user.ErrNotFound for an unknown handle.
	CreatePublisher(ctx context.Context, p *Publisher) error
	// ListPublishers returns every publisher, oldest first.
	ListPublishers(ctx context.Context) ([]Publisher, error)
	// FindPublisher returns the publisher of the repository at the issuer,
	// or ErrNotFound.
	FindPublisher(ctx context.Context, issuer, repository string) (*Publisher, error)
	// TrustsIssuer reports whether any publisher names the issuer.
	TrustsIssuer(ctx context.Context, issuer string) (bool, error)
	// UsePublisher sets when the publisher last gave a key, and its
	// RepositoryID if it has none yet.
	UsePublisher(ctx context.Context, id int64, at time.Time, repositoryID string) error
	// DeletePublisher removes the publisher, or ErrNotFound.
	DeletePublisher(ctx context.Context, id int64) error
}

// Keys issues the keys jobs get, and revokes one that a later exchange of
// the same token replaces. user.Service implements it.
type Keys interface {
	IssueKey(ctx context.Context, req user.IssueKeyRequest) (*user.APIKey, string, error)
	RevokeKey(ctx context.Context, ref user.KeyRef) error
}

// Options configures the Service. Audience is required.
type Options struct {
	// Audience is what a job's token must be issued for: the address of
	// the instance's API, so a token made for another service gets no key.
	Audience string
	// HTTPClient reaches the issuers; nil is a client that gives each
	// request ten seconds.
	HTTPClient *http.Client
	// MaxKeyTTL is the longest any key of the instance lasts; 0 is no
	// limit. A publisher's lifetime stays within it.
	MaxKeyTTL time.Duration
	Logger    *slog.Logger // nil uses slog.Default()
	Now       func() time.Time
}

// Service adds and removes publishers and exchanges tokens.
type Service struct {
	store Store
	keys  Keys
	audit audit.Recorder
	opts  Options

	log *slog.Logger
	// client reaches the issuers, and failures counts its requests that got
	// no answer or a refusal.
	client   *http.Client
	failures atomic.Int64

	mu sync.Mutex
	// verifiers holds, per issuer, what checks its tokens; discovery runs
	// once for each.
	verifiers map[string]*gooidc.IDTokenVerifier
	// issued remembers the key each token got, until the token expires.
	issued map[[sha256.Size]byte]issuedKey
}

type issuedKey struct {
	handle, prefix string
	until          time.Time
}

// New returns a Service. A nil recorder records nothing.
func New(store Store, keys Keys, rec audit.Recorder, opts Options) *Service {
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: requestTimeout}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	s := &Service{store: store, keys: keys, audit: rec, opts: opts, log: opts.Logger,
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

// watched is the transport of the issuers' client. It counts the requests
// that got no answer or a refusal, which is how a token that fails for want
// of the issuer's keys is told from one that is forged, and it bounds what
// is read of an answer.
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

// Audience is what a job's token must be issued for.
func (s *Service) Audience() string { return s.opts.Audience }

// AddRequest describes a new publisher.
type AddRequest struct {
	// Issuer is an https address, or "github" or "gitlab" for the hosted
	// services.
	Issuer     string
	Repository string
	Handle     string
	Slugs      []string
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
		Issuer: issuer, Repository: repo, Handle: strings.TrimSpace(req.Handle), Slugs: slugs,
		Scopes: intersect(auth.MemberScopes, scopes), TTL: ttl, CreatedBy: actor(ctx), CreatedAt: s.opts.Now(),
	}
	if err := s.store.CreatePublisher(ctx, p); err != nil {
		return nil, err
	}
	s.record(ctx, audit.PublisherCreate, p)
	return p, nil
}

// List returns every publisher, oldest first.
func (s *Service) List(ctx context.Context) ([]Publisher, error) {
	return s.store.ListPublishers(ctx)
}

// Remove deletes the publisher with id. Keys its jobs hold last until they
// expire. ErrNotFound.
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

// claims are what a CI's token says of the job, by the names GitHub and
// GitLab give them.
type claims struct {
	Repository   string `json:"repository"`
	RepositoryID id     `json:"repository_id"`
	RunID        id     `json:"run_id"`
	ProjectPath  string `json:"project_path"`
	ProjectID    id     `json:"project_id"`
	PipelineID   id     `json:"pipeline_id"`
	Ref          string `json:"ref"`
	SHA          string `json:"sha"`
}

// id is a claim that one CI writes as a string and another as a number.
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

func (c claims) run() string {
	if c.RunID != "" {
		return string(c.RunID)
	}
	return string(c.PipelineID)
}

// Exchange gives the job that holds token a key: the token must be signed by
// an issuer some publisher names, be issued for Audience, be in date, and
// name a repository that has a publisher at that issuer, under the id that
// publisher first saw. A token exchanged again gets a new key in place of
// the one it got before. ErrRefused, ErrIssuerDown, and what
// user.Service.IssueKey returns for the member.
func (s *Service) Exchange(ctx context.Context, token string) (*user.APIKey, string, error) {
	if len(token) > maxTokenBytes {
		return nil, "", fmt.Errorf("%w: it is longer than %d bytes", ErrRefused, maxTokenBytes)
	}
	// The claims are read before the signature is checked only to find
	// whose keys check it and to say why it fails, and only issuers an
	// admin named are asked for theirs.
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
	p, err := s.store.FindPublisher(ctx, issuer, repo)
	if errors.Is(err, ErrNotFound) {
		s.log.InfoContext(ctx, "publisher: token refused", "issuer", issuer, "repository", repo, "why", "no publisher names the repository")
		return nil, "", fmt.Errorf("%w: no publisher names the repository %s", ErrRefused, repo)
	}
	if err != nil {
		return nil, "", err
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
	// The key is issued either way; these are for whoever reads the list
	// and the log.
	if err := s.store.UsePublisher(ctx, p.ID, s.opts.Now(), repoID); err != nil {
		s.log.WarnContext(ctx, "publisher: the use of a publisher was not written", "id", p.ID, "err", err)
	}
	if s.audit != nil {
		_ = s.audit.Record(ctx, audit.Event{At: s.opts.Now(), Actor: p.Handle, Action: audit.PublisherKey, Subject: p.Handle, Details: map[string]string{
			"id": strconv.FormatInt(p.ID, 10), "issuer": p.Issuer, "repository": p.Repository, "repository_id": repoID,
			"run": c.run(), "ref": c.Ref, "sha": c.SHA, "prefix": k.Prefix, "handle": p.Handle,
		}})
	}
	return k, key, nil
}

// replace makes room for the key of the token with sum: it forgets the
// tokens that have expired and revokes the key this token got before, so a
// token that is exchanged over and over holds one key, not one for each
// time. It reports false when too many tokens are remembered to take one
// more.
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

// why says what is wrong with a token that did not verify, from its own
// claims: the caller is told about the token it sent and nothing else.
func (s *Service) why(u unverified) string {
	switch {
	case u.Expiry != 0 && !s.opts.Now().Before(time.Unix(u.Expiry, 0)):
		return "it has expired"
	case !slices.Contains(u.Audience, s.opts.Audience):
		return "it was issued for another audience; a job asks its CI for a token with the audience " + s.opts.Audience
	}
	return "its signature does not verify"
}

// verifier returns what checks the tokens of issuer, discovering its
// signing keys the first time.
func (s *Service) verifier(ctx context.Context, issuer string) (*gooidc.IDTokenVerifier, error) {
	s.mu.Lock()
	v := s.verifiers[issuer]
	s.mu.Unlock()
	if v != nil {
		return v, nil
	}
	// Detached from the request: the verifier fetches keys with this
	// client for as long as it lives.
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

// unverified are the claims of a token read without checking its signature.
type unverified struct {
	Issuer   string   `json:"iss"`
	Audience audience `json:"aud"`
	Expiry   int64    `json:"exp"`
}

// audience is the aud claim, one string or a list of them.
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

// readUnverified reads the claims of a compact JWT that names its issuer.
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

// unverifiedIssuer reads the iss claim of a compact JWT without checking
// its signature.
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
	// Kept as written: it is matched against the iss of tokens to the
	// letter, a trailing slash included.
	issuer := strings.TrimSpace(in)
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: the issuer %q must be github, gitlab or an https address", ErrInvalid, in)
	}
	return issuer, nil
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

// FormatTTL prints d without the zero units time.Duration ends in: 30m for
// 30m0s, 1h for 1h0m0s.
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

func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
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
	_ = s.audit.Record(ctx, audit.Event{At: s.opts.Now(), Actor: actor(ctx), Action: action, Subject: p.Handle, Details: map[string]string{
		"id": strconv.FormatInt(p.ID, 10), "issuer": p.Issuer, "repository": p.Repository, "handle": p.Handle,
		"slugs": strings.Join(p.Slugs, " "), "scopes": strings.Join(p.Scopes, " "), "ttl": FormatTTL(p.TTL),
	}})
}
