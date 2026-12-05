package session

import (
	"context"
	"errors"
	"net/http"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/middleware"
)

const FormField = "form_token"

const maxFormBytes = 64 << 10

// The refusals of Require and CheckForm, each counted before it is returned; the host writes the page.
var (
	// ErrSignInStarted: the response is written.
	ErrSignInStarted = errors.New("session: sent to sign in")
	ErrSignedOut     = errors.New("session: not signed in")
	ErrBadForm       = errors.New("session: form not readable")
	ErrFormToken     = errors.New("session: form token not valid")
	ErrRefused       = errors.New("session: refused")
)

// Require returns ErrSignInStarted or ErrSignedOut without a session. What the
// person may do is still the caller's to check.
func (m *Manager) Require(w http.ResponseWriter, r *http.Request) (*Session, error) {
	sess, err := m.Get(r)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, m.SignedOut(w, r)
	}
	return sess, nil
}

// Guard returns the session and the request carrying the principal admit says
// the person acts as. A person admit turns away is counted and refused with
// ErrRefused, the session still returned for the host's page. With form set the
// posted form must carry the session's token.
func (m *Manager) Guard(w http.ResponseWriter, r *http.Request, form bool, admit func(*Session) (auth.Principal, bool)) (*Session, *http.Request, error) {
	sess, err := m.Require(w, r)
	if err != nil {
		return nil, r, err
	}
	p, ok := admit(sess)
	if !ok {
		m.Refuse(r.Context())
		return sess, r, ErrRefused
	}
	if form {
		if err := sess.CheckForm(w, r); err != nil {
			return sess, r, err
		}
	}
	m.Admit(r.Context(), p)
	return sess, r.WithContext(auth.ContextWithPrincipal(r.Context(), p)), nil
}

// SignedOut answers a request whose session is gone or names a person who is.
func (m *Manager) SignedOut(w http.ResponseWriter, r *http.Request) error {
	result := auth.ResultMissing
	if m.Presented(r) {
		result = auth.ResultInvalid
	}
	m.auth.Record(r.Context(), result, nil)
	if middleware.Navigation(r) {
		m.SignIn(w, r, r.URL.RequestURI())
		return ErrSignInStarted
	}
	return ErrSignedOut
}

// CheckForm reads the posted form, bounded in size: ErrBadForm or ErrFormToken.
func (s *Session) CheckForm(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		return ErrBadForm
	}
	if !s.ValidForm(r.PostForm.Get(FormField)) {
		s.m.auth.Record(r.Context(), auth.ResultForbidden, nil)
		return ErrFormToken
	}
	return nil
}

func (m *Manager) Admit(ctx context.Context, p auth.Principal) {
	m.auth.Record(ctx, auth.ResultOK, &p)
}

func (m *Manager) Refuse(ctx context.Context) {
	m.auth.Record(ctx, auth.ResultForbidden, nil)
}

// Callback writes nothing but the cookie on an error, ErrSignIn among them.
func (m *Manager) Callback(w http.ResponseWriter, r *http.Request) (*Session, error) {
	sess, path, err := m.Open(w, r)
	if err != nil {
		return nil, err
	}
	// Location is set as is: http.Redirect would clean the path, which can turn a
	// path on this host into one a browser reads as another host's.
	w.Header().Set("Location", path)
	w.WriteHeader(http.StatusFound)
	return sess, nil
}

// SignOut ends the sign-in on every host; a browser whose session already ended
// is signed out all the same.
func (m *Manager) SignOut(w http.ResponseWriter, r *http.Request) error {
	sess, err := m.Get(r)
	if err != nil {
		return err
	}
	if sess != nil {
		if err := sess.CheckForm(w, r); err != nil {
			if errors.Is(err, ErrBadForm) {
				m.Refuse(r.Context())
			}
			return err
		}
	}
	return m.End(w, r)
}
