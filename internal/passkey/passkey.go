// Package passkey runs the WebAuthn ceremonies of built-in accounts. A ceremony
// keeps no server state: the page carries the challenge in a token sealed with a
// key of this process and bound to its purpose, and the challenge is taken once.
// Every passkey is discoverable and verifies its user.
package passkey

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"golang.org/x/net/publicsuffix"

	"github.com/PeterBooker/kazari/internal/seal"
	"github.com/PeterBooker/kazari/internal/user"
)

var (
	// ErrExpired: the ceremony is unknown to this process, used, another's, or older than Options.TTL.
	ErrExpired = errors.New("passkey: ceremony expired")
	// ErrRejected: the answer does not verify or names an unknown, removed or another
	// person's passkey; never told apart.
	ErrRejected = errors.New("passkey: not accepted")
)

// Supported reports whether passkeys can work on baseDomain: browsers need a
// registrable domain shared by the apex and the sign-in host, which localhost and
// public suffixes such as github.io are not.
func Supported(baseDomain string) bool {
	_, err := publicsuffix.EffectiveTLDPlusOne(strings.TrimSuffix(baseDomain, "."))
	return err == nil && !strings.EqualFold(baseDomain, "localhost")
}

const DefaultTTL = 15 * time.Minute

type Users interface {
	PasskeyUserID(ctx context.Context, handle string) ([]byte, error)
	Passkeys(ctx context.Context, handle string) ([]user.Passkey, error)
	AddPasskey(ctx context.Context, handle string, p user.NewPasskey) (*user.Passkey, error)
	PasskeyByCredential(ctx context.Context, credentialID []byte) (*user.Passkey, *user.User, []byte, error)
	PasskeyUsed(ctx context.Context, id int64, record []byte) error
}

type Options struct {
	// RPID is the base domain, shared by the apex and the sign-in host.
	RPID string
	// Origins are the pages' origins; an answer from any other is refused.
	Origins []string
	TTL     time.Duration
	Now     func() time.Time
}

type Service struct {
	users Users
	wa    *webauthn.WebAuthn
	opts  Options
	once  *seal.Once
}

func New(users Users, opts Options) (*Service, error) {
	if opts.TTL <= 0 {
		opts.TTL = DefaultTTL
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	required := true
	wa, err := webauthn.New(&webauthn.Config{
		RPID:                  opts.RPID,
		RPDisplayName:         "Kazari",
		RPOrigins:             opts.Origins,
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			RequireResidentKey: &required,
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			UserVerification:   protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Timeout: opts.TTL, TimeoutUVD: opts.TTL},
			Registration: webauthn.TimeoutConfig{Timeout: opts.TTL, TimeoutUVD: opts.TTL},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("passkey: %w", err)
	}
	s := &Service{users: users, wa: wa, opts: opts, once: seal.NewOnce(opts.TTL, opts.Now)}
	return s, nil
}

type Ceremony struct {
	Options string
	Token   string
}

const (
	kindCreate  = "create"
	kindGet     = "get"
	kindConfirm = "confirm"
)

type account struct {
	id          []byte
	name, shown string
	creds       []webauthn.Credential
}

func (a *account) WebAuthnID() []byte                         { return a.id }
func (a *account) WebAuthnName() string                       { return a.name }
func (a *account) WebAuthnDisplayName() string                { return a.shown }
func (a *account) WebAuthnCredentials() []webauthn.Credential { return a.creds }

func accountOf(u *user.User, id []byte) *account {
	shown := u.DisplayName
	if shown == "" {
		shown = u.Handle
	}
	return &account{id: id, name: u.Handle, shown: shown}
}

func (s *Service) Registration(ctx context.Context, u *user.User) (Ceremony, error) {
	id, err := s.users.PasskeyUserID(ctx, u.Handle)
	if err != nil {
		return Ceremony{}, err
	}
	held, err := s.users.Passkeys(ctx, u.Handle)
	if err != nil {
		return Ceremony{}, err
	}
	exclude := make([]protocol.CredentialDescriptor, 0, len(held))
	for _, p := range held {
		exclude = append(exclude, protocol.CredentialDescriptor{Type: protocol.PublicKeyCredentialType, CredentialID: p.CredentialID})
	}
	creation, sess, err := s.wa.BeginRegistration(accountOf(u, id), webauthn.WithExclusions(exclude))
	if err != nil {
		return Ceremony{}, fmt.Errorf("passkey: begin registration: %w", err)
	}
	return s.ceremony(kindCreate, u.Handle, creation.Response, sess)
}

// Register returns ErrExpired, ErrRejected, and the errors of user.Service.AddPasskey.
func (s *Service) Register(ctx context.Context, u *user.User, token, response, name string) (*user.Passkey, error) {
	sess, err := s.open(kindCreate, u.Handle, token)
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes([]byte(response))
	if err != nil {
		return nil, ErrRejected
	}
	cred, err := s.wa.CreateCredential(accountOf(u, sess.UserID), *sess, parsed)
	if err != nil {
		return nil, ErrRejected
	}
	record, err := json.Marshal(cred)
	if err != nil {
		return nil, fmt.Errorf("passkey: encode credential: %w", err)
	}
	return s.users.AddPasskey(ctx, u.Handle, user.NewPasskey{UserID: sess.UserID, CredentialID: cred.ID, Record: record, Name: name})
}

func (s *Service) SignIn() (Ceremony, error) {
	assertion, sess, err := s.wa.BeginDiscoverableLogin()
	if err != nil {
		return Ceremony{}, fmt.Errorf("passkey: begin sign-in: %w", err)
	}
	return s.ceremony(kindGet, "", assertion.Response, sess)
}

// Verify returns ErrExpired or ErrRejected.
func (s *Service) Verify(ctx context.Context, token, response string) (*user.User, error) {
	sess, err := s.open(kindGet, "", token)
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes([]byte(response))
	if err != nil {
		return nil, ErrRejected
	}
	var (
		key     *user.Passkey
		person  *user.User
		lookErr error
	)
	handler := func(rawID, userHandle []byte) (webauthn.User, error) {
		p, u, id, err := s.users.PasskeyByCredential(ctx, rawID)
		if err != nil {
			if !errors.Is(err, user.ErrPasskeyNotFound) {
				lookErr = err
			}
			return nil, err
		}
		if !bytes.Equal(id, userHandle) {
			return nil, user.ErrPasskeyNotFound
		}
		cred, err := decode(*p)
		if err != nil {
			lookErr = err
			return nil, err
		}
		key, person = p, u
		a := accountOf(u, id)
		a.creds = []webauthn.Credential{cred}
		return a, nil
	}
	_, cred, err := s.wa.ValidatePasskeyLogin(handler, *sess, parsed)
	if lookErr != nil {
		return nil, lookErr
	}
	// A counter that went back means a copy exists; synced passkeys count nothing, so
	// this only concerns security keys.
	if err != nil || cred.Authenticator.CloneWarning {
		return nil, ErrRejected
	}
	if err := s.keep(ctx, key.ID, cred); err != nil {
		return nil, err
	}
	return person, nil
}

// Confirmation begins a check that u is at the browser with one of u's own
// passkeys; ok is false when u has none.
func (s *Service) Confirmation(ctx context.Context, u *user.User) (_ Ceremony, ok bool, err error) {
	a, _, err := s.holder(ctx, u)
	if err != nil || len(a.creds) == 0 {
		return Ceremony{}, false, err
	}
	assertion, sess, err := s.wa.BeginLogin(a)
	if err != nil {
		return Ceremony{}, false, fmt.Errorf("passkey: begin confirmation: %w", err)
	}
	c, err := s.ceremony(kindConfirm, u.Handle, assertion.Response, sess)
	return c, err == nil, err
}

// Confirm returns ErrExpired or ErrRejected.
func (s *Service) Confirm(ctx context.Context, u *user.User, token, response string) error {
	sess, err := s.open(kindConfirm, u.Handle, token)
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes([]byte(response))
	if err != nil {
		return ErrRejected
	}
	a, held, err := s.holder(ctx, u)
	if err != nil {
		return err
	}
	cred, err := s.wa.ValidateLogin(a, *sess, parsed)
	if err != nil || cred.Authenticator.CloneWarning {
		return ErrRejected
	}
	for _, p := range held {
		if bytes.Equal(p.CredentialID, cred.ID) {
			return s.keep(ctx, p.ID, cred)
		}
	}
	return ErrRejected
}

func (s *Service) holder(ctx context.Context, u *user.User) (*account, []user.Passkey, error) {
	id, err := s.users.PasskeyUserID(ctx, u.Handle)
	if err != nil {
		return nil, nil, err
	}
	held, err := s.users.Passkeys(ctx, u.Handle)
	if err != nil {
		return nil, nil, err
	}
	a := accountOf(u, id)
	for _, p := range held {
		cred, err := decode(p)
		if err != nil {
			return nil, nil, err
		}
		a.creds = append(a.creds, cred)
	}
	return a, held, nil
}

func decode(p user.Passkey) (webauthn.Credential, error) {
	var cred webauthn.Credential
	if err := json.Unmarshal(p.Record, &cred); err != nil {
		return cred, fmt.Errorf("passkey: decode credential %d: %w", p.ID, err)
	}
	return cred, nil
}

func (s *Service) keep(ctx context.Context, id int64, cred *webauthn.Credential) error {
	record, err := json.Marshal(cred)
	if err != nil {
		return fmt.Errorf("passkey: encode credential: %w", err)
	}
	return s.users.PasskeyUsed(ctx, id, record)
}

func (s *Service) ceremony(kind, bind string, options any, sess *webauthn.SessionData) (Ceremony, error) {
	opts, err := json.Marshal(options)
	if err != nil {
		return Ceremony{}, fmt.Errorf("passkey: encode options: %w", err)
	}
	payload, err := json.Marshal(sess)
	if err != nil {
		return Ceremony{}, fmt.Errorf("passkey: encode ceremony: %w", err)
	}
	return Ceremony{Options: string(opts), Token: s.once.Seal(purpose(kind, bind), payload)}, nil
}

// open takes the session so that the token works once.
func (s *Service) open(kind, bind, token string) (*webauthn.SessionData, error) {
	payload, err := s.once.Open(purpose(kind, bind), token)
	if err != nil {
		return nil, ErrExpired
	}
	var sess webauthn.SessionData
	if err := json.Unmarshal(payload, &sess); err != nil || sess.Challenge == "" {
		return nil, ErrExpired
	}
	return &sess, nil
}

func purpose(kind, bind string) string {
	return "passkey\x00" + kind + "\x00" + bind
}
