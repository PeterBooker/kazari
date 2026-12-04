package artifact

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/PeterBooker/kazari/internal/audit"
)

// Share link tokens are kzs_<prefix>_<secret>, lower-case unpadded base32
// like API keys: an 8-character prefix that names the link (40 bits) and a
// 52-character secret (256 bits).
const (
	LinkTokenPrefix = "kzs_"
	linkPrefixBytes = 5
	linkSecretBytes = 32
	linkPrefixLen   = 8
	linkSecretLen   = 52
)

var linkEncoding = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// newLinkToken returns a fresh token and its prefix.
func newLinkToken() (token, prefix string) {
	var b [linkPrefixBytes + linkSecretBytes]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand panics on failure)
	prefix = linkEncoding.EncodeToString(b[:linkPrefixBytes])
	return LinkTokenPrefix + prefix + "_" + linkEncoding.EncodeToString(b[linkPrefixBytes:]), prefix
}

// IsLinkToken reports whether s has the exact shape of a share link token.
func IsLinkToken(s string) bool {
	rest, ok := strings.CutPrefix(s, LinkTokenPrefix)
	if !ok {
		return false
	}
	prefix, secret, ok := strings.Cut(rest, "_")
	return ok && len(prefix) == linkPrefixLen && len(secret) == linkSecretLen && isBase32(prefix) && isBase32(secret)
}

func isBase32(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

// IsLinkCookie reports whether s has the shape of the view cookie a share
// link sets: its token, followed for a link with a password by a dot and
// the proof that the password was given.
func IsLinkCookie(s string) bool {
	token, _, _ := splitLinkCookie(s)
	return IsLinkToken(token)
}

// splitLinkCookie splits a view cookie at its first dot into the token and
// the proof, and says whether there was a dot: "token." holds an empty
// proof, which is not the same as none.
func splitLinkCookie(s string) (token, proof string, hasProof bool) {
	return strings.Cut(s, ".")
}

// Share-link passwords are ShareLinkPasswordMin to ShareLinkPasswordMax
// characters.
const (
	ShareLinkPasswordMin = 12
	ShareLinkPasswordMax = 256
)

// ErrLinkPassword matches, with errors.Is, a refusal of a share link's
// password, so a form can put it beside the password; the error's code is
// still invalid_argument.
var ErrLinkPassword = errors.New("artifact: share link password refused")

type linkPasswordError struct{ error }

func (e linkPasswordError) Is(target error) bool { return target == ErrLinkPassword }
func (e linkPasswordError) Unwrap() error        { return e.error }

// CheckLinkPassword refuses a share link's password that is not
// ShareLinkPasswordMin to ShareLinkPasswordMax characters of UTF-8.
func CheckLinkPassword(password string) error {
	n := utf8.RuneCountInString(password)
	if !utf8.ValidString(password) || n < ShareLinkPasswordMin || n > ShareLinkPasswordMax {
		return linkPasswordError{Errorf(ErrInvalidArgument, "a share link's password is %d to %d characters",
			ShareLinkPasswordMin, ShareLinkPasswordMax)}
	}
	return nil
}

// linkProof is what a correct password adds to a link's cookie: an HMAC of
// the token keyed with the stored password hash, which the URL does not
// carry.
func linkProof(passwordHash, token string) string {
	m := hmac.New(sha256.New, []byte(passwordHash))
	m.Write([]byte(token))
	return linkEncoding.EncodeToString(m.Sum(nil))
}

// hashLinkToken is the stored form of a token: hex SHA-256.
func hashLinkToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// ShareLinks creates, opens and revokes the links that open a members
// artifact without signing in. It is safe for concurrent use.
type ShareLinks struct {
	store LinkStore

	get      func(ctx context.Context, slug string) (*Artifact, error)
	involved func(ctx context.Context, actor Actor, slug string) (bool, error)
	writable func(actor Actor, a *Artifact, involved, allowDeleted bool) error
	record   func(ctx context.Context, actor Actor, action, slug string, details map[string]string)
	now      func() time.Time

	maxTTL    time.Duration
	passwords Passwords
	review    bool
	version   func(ctx context.Context, slug string, number int) (*Version, error)
	tracer    trace.Tracer
	ops       metric.Int64Counter
}

// NewShareLinks returns the share links of arts' artifacts, kept in store.
// A link follows arts' rules for who may change an artifact, its clock, its
// audit trail and its Options.MaxShareLinkTTL, Options.Passwords and
// Options.Review.
func NewShareLinks(store LinkStore, arts *Service) *ShareLinks {
	return &ShareLinks{
		store:     store,
		get:       arts.store.Get,
		involved:  arts.involved,
		writable:  arts.checkWritable,
		record:    arts.record,
		now:       arts.now,
		maxTTL:    arts.opts.MaxShareLinkTTL,
		passwords: arts.opts.Passwords,
		review:    arts.opts.Review,
		version:   arts.store.GetVersion,
		tracer:    arts.tracer,
		ops:       arts.m.shareLinks,
	}
}

func (s *ShareLinks) span(ctx context.Context, name, slug string) (context.Context, trace.Span) {
	return startSpan(ctx, s.tracer, name, slug)
}

// shareable loads slug for a share-link change by actor: the artifact must
// be live or unpublished (not deleted or purged), readable by actor and
// changeable under the write policy, the same rules as a visibility change.
func (s *ShareLinks) shareable(ctx context.Context, actor Actor, slug string) (*Artifact, error) {
	if actor.Handle == "" {
		return nil, Errorf(ErrForbidden, "an authenticated actor is required")
	}
	if err := checkSlug(actor, slug); err != nil {
		return nil, err
	}
	a, err := s.get(ctx, slug)
	if err != nil {
		return nil, err
	}
	involved, err := s.involved(ctx, actor, slug)
	if err != nil {
		return nil, err
	}
	return a, s.writable(actor, a, involved, false)
}

// LinkRequest is what a new share link is like.
type LinkRequest struct {
	// Label is a note such as who the link is for.
	Label string
	// TTL is how long the link works: 0 or less means DefaultShareLinkTTL,
	// capped at Options.MaxShareLinkTTL, and a longer one is
	// ErrInvalidArgument.
	TTL time.Duration
	// Password, when not empty, must be given before the link opens
	// anything.
	Password string
	// Comment gives the link the right to comment: it opens the review
	// hosts, on an instance that keeps comments.
	Comment bool
	// Version names a version, which the link then opens even while it is
	// staged; 0 names none.
	Version int
}

// CreateShareLink is Create for a link that opens the page and nothing
// more.
func (s *ShareLinks) CreateShareLink(ctx context.Context, actor Actor, slug, label string, ttl time.Duration, password string) (*ShareLink, string, error) {
	return s.Create(ctx, actor, slug, LinkRequest{Label: label, TTL: ttl, Password: password})
}

// Create creates a link that opens slug without signing in. It returns the
// link and its token, which is never available again.
func (s *ShareLinks) Create(ctx context.Context, actor Actor, slug string, req LinkRequest) (_ *ShareLink, _ string, err error) {
	ctx, span := s.span(ctx, "artifact.share_link.create", slug)
	defer func() {
		countOutcome(ctx, s.ops, err, shareOperationKey.String("create"))
		endSpan(span, err)
	}()
	if err := checkSlug(actor, slug); err != nil {
		return nil, "", err
	}
	ttl, password := req.TTL, req.Password
	if ttl > s.maxTTL {
		return nil, "", Errorf(ErrInvalidArgument, "a share link may live at most %s", formatTTL(s.maxTTL))
	}
	if ttl <= 0 {
		ttl = min(DefaultShareLinkTTL, s.maxTTL)
	}
	if err := validateText("label", req.Label, LabelMaxBytes, false); err != nil {
		return nil, "", err
	}
	if password != "" {
		if err := CheckLinkPassword(password); err != nil {
			return nil, "", err
		}
		if s.passwords == nil {
			return nil, "", linkPasswordError{Errorf(ErrInvalidArgument, "this instance cannot keep share-link passwords")}
		}
	}
	if req.Comment && !s.review {
		return nil, "", Errorf(ErrInvalidArgument, "comments are turned off on this instance, so a share link cannot carry the right to comment")
	}
	a, err := s.shareable(ctx, actor, slug)
	if err != nil {
		return nil, "", err
	}
	// The link would open nothing: an unpublished page is served to nobody.
	if a.UnpublishedAt != nil {
		return nil, "", Errorf(ErrInvalidArgument,
			"%s is unpublished, so a share link would open nothing; set its visibility to members first", slug)
	}
	if req.Version != 0 {
		if req.Version < 0 || req.Version > a.LatestVersion {
			return nil, "", Errorf(ErrVersionNotFound, "%s has no version %d; its latest is %d", slug, req.Version, a.LatestVersion)
		}
		if _, err := s.version(ctx, slug, req.Version); err != nil {
			return nil, "", err
		}
	}
	if _, ok := ReviewLabel(slug, req.Version); req.Comment && !ok {
		return nil, "", Errorf(ErrInvalidArgument, "the slug %s is too long for a review address, so a share link to it cannot "+
			"carry the right to comment", slug)
	}
	var passwordHash string
	if password != "" {
		if passwordHash, err = s.passwords.HashPassword(ctx, password); err != nil {
			return nil, "", err
		}
	}
	token, prefix := newLinkToken()
	now := s.now()
	l := &ShareLink{Prefix: prefix, Label: req.Label, CreatedBy: actor.Handle, CreatedAt: now, ExpiresAt: now.Add(ttl),
		HasPassword: password != "", MayComment: req.Comment, Version: req.Version}
	if err := s.store.CreateShareLink(ctx, slug, l, hashLinkToken(token), passwordHash); err != nil {
		return nil, "", err
	}
	details := map[string]string{"prefix": prefix, "expires_at": l.ExpiresAt.Format(time.RFC3339)}
	if l.Label != "" {
		details["label"] = l.Label
	}
	if l.HasPassword {
		details["password"] = "true"
	}
	if l.MayComment {
		details["comment"] = "true"
	}
	if l.Version != 0 {
		details["version"] = strconv.Itoa(l.Version)
	}
	s.record(ctx, actor, audit.ShareLinkCreate, slug, details)
	return l, token, nil
}

// ListShareLinks returns slug's links, newest first, to an actor who may
// change its sharing.
func (s *ShareLinks) ListShareLinks(ctx context.Context, actor Actor, slug string) ([]ShareLink, error) {
	if _, err := s.shareable(ctx, actor, slug); err != nil {
		return nil, err
	}
	return s.store.ListShareLinks(ctx, slug)
}

// RevokeShareLink ends the link with prefix at once; browsers that opened
// it lose access on their next request. Revoking twice is not an error.
func (s *ShareLinks) RevokeShareLink(ctx context.Context, actor Actor, slug, prefix string) (err error) {
	ctx, span := s.span(ctx, "artifact.share_link.revoke", slug)
	defer func() {
		countOutcome(ctx, s.ops, err, shareOperationKey.String("revoke"))
		endSpan(span, err)
	}()
	if _, err := s.shareable(ctx, actor, slug); err != nil {
		return err
	}
	if err := s.store.RevokeShareLink(ctx, slug, prefix, s.now()); err != nil {
		return err
	}
	s.record(ctx, actor, audit.ShareLinkRevoke, slug, map[string]string{"prefix": prefix})
	return nil
}

// RevokeUserShareLinks ends every link handle created, on any artifact, so a
// disabled user keeps no way in. It is wired to user.Options.OnDisable, so
// enabling the user does not restore them.
func (s *ShareLinks) RevokeUserShareLinks(ctx context.Context, actor Actor, handle string) (err error) {
	ctx, span := s.span(ctx, "artifact.share_link.revoke_user", "")
	defer func() { endSpan(span, err) }()
	revoked, err := s.store.RevokeUserShareLinks(ctx, handle, s.now())
	if err != nil {
		countOutcome(ctx, s.ops, err, shareOperationKey.String("revoke"))
		return err
	}
	for _, l := range revoked {
		countOutcome(ctx, s.ops, nil, shareOperationKey.String("revoke"))
		s.record(ctx, actor, audit.ShareLinkRevoke, l.Slug, map[string]string{"prefix": l.Prefix, "created_by": handle})
	}
	return nil
}

// activeLink returns slug's active link for token and its password hash;
// anything else is ErrLinkNotFound.
func (s *ShareLinks) activeLink(ctx context.Context, slug, token string) (*ShareLink, string, error) {
	if !IsLinkToken(token) {
		return nil, "", ErrLinkNotFound
	}
	l, passwordHash, err := s.store.ShareLink(ctx, slug, hashLinkToken(token))
	if err != nil {
		return nil, "", err
	}
	if !l.Active(s.now()) {
		return nil, "", ErrLinkNotFound
	}
	return l, passwordHash, nil
}

// FindShareLink returns slug's active link for its token, and counts
// nothing: what OpenShareLink or UnlockShareLink would open. Anything else
// is ErrLinkNotFound.
func (s *ShareLinks) FindShareLink(ctx context.Context, slug, token string) (*ShareLink, error) {
	l, _, err := s.activeLink(ctx, slug, token)
	return l, err
}

// CheckShareLink returns slug's active link for the view cookie a browser
// was given when it opened the link, for the serving path: the token alone,
// or for a link with a password the token and the proof that the password
// was given. Anything else (a malformed, unknown, revoked or expired token,
// a missing or wrong proof, or another artifact's link) is ErrLinkNotFound.
func (s *ShareLinks) CheckShareLink(ctx context.Context, slug, cookie string) (*ShareLink, error) {
	token, proof, hasProof := splitLinkCookie(cookie)
	l, passwordHash, err := s.activeLink(ctx, slug, token)
	if err != nil {
		return nil, err
	}
	if hasProof != (passwordHash != "") {
		return nil, ErrLinkNotFound
	}
	if hasProof && !hmac.Equal([]byte(proof), []byte(linkProof(passwordHash, token))) {
		return nil, ErrLinkNotFound
	}
	return l, nil
}

// OpenShareLink is a browser opening the link with its token: it returns
// the link and the view cookie that opens slug, and counts the use. A link
// with a password returns no cookie and counts nothing: the browser asks
// for the password and calls UnlockShareLink.
func (s *ShareLinks) OpenShareLink(ctx context.Context, slug, token string) (_ *ShareLink, cookie string, err error) {
	ctx, span := s.span(ctx, "artifact.share_link.open", slug)
	defer func() { countOutcome(ctx, s.ops, err, shareOperationKey.String("open")); endSpan(span, err) }()
	l, passwordHash, err := s.activeLink(ctx, slug, token)
	if err != nil {
		return nil, "", err
	}
	if passwordHash != "" {
		return l, "", nil
	}
	return s.used(ctx, slug, l, token)
}

// UnlockShareLink opens a link with its password: a wrong password is
// ErrForbidden, the right one returns the link and its view cookie and
// counts the use. Slowing guesses down is the caller's part.
func (s *ShareLinks) UnlockShareLink(ctx context.Context, slug, token, password string) (_ *ShareLink, cookie string, err error) {
	ctx, span := s.span(ctx, "artifact.share_link.unlock", slug)
	defer func() {
		countOutcome(ctx, s.ops, err, shareOperationKey.String("unlock"))
		endSpan(span, err)
	}()
	l, passwordHash, err := s.activeLink(ctx, slug, token)
	if err != nil {
		return nil, "", err
	}
	if passwordHash == "" || s.passwords == nil {
		return nil, "", ErrLinkNotFound
	}
	ok, err := s.passwords.VerifyPassword(ctx, passwordHash, password)
	if err != nil {
		return nil, "", err
	}
	if !ok {
		return nil, "", Errorf(ErrForbidden, "the password is not right")
	}
	return s.used(ctx, slug, l, token+"."+linkProof(passwordHash, token))
}

// used counts one opening of l and returns it with cookie.
func (s *ShareLinks) used(ctx context.Context, slug string, l *ShareLink, cookie string) (*ShareLink, string, error) {
	now := s.now()
	if err := s.store.UseShareLink(ctx, slug, l.Prefix, now); err != nil {
		return nil, "", err
	}
	l.Uses++
	l.LastUsedAt = &now
	return l, cookie, nil
}

// formatTTL prints a whole number of days as "90d", anything else as a
// Go duration.
func formatTTL(d time.Duration) string {
	const day = 24 * time.Hour
	if d%day == 0 {
		return strconv.FormatInt(int64(d/day), 10) + "d"
	}
	return d.String()
}
