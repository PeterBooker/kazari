package account

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/user"
)

type recoveryPage struct {
	base
	Codes []string
}

// newRecoveryCodes requires confirmation, and shows the codes in the POST's answer.
func (s *server) newRecoveryCodes(w http.ResponseWriter, r *http.Request, v visit) {
	if s.refused(w, r, v, "recovery", accountPageData{}) {
		return
	}
	codes, err := s.d.Users.NewRecoveryCodes(r.Context(), v.user.Handle)
	if err != nil {
		s.fail(w, r, "make recovery codes", err)
		return
	}
	s.render(w, r, http.StatusOK, "recovery", recoveryPage{base: s.baseFor(v), Codes: codes})
}

type recoverPageData struct {
	base
	MinLength, MaxLength int
	Login                string
	Err                  string
	Seconds              int
	// Pending is the sign-in the person left, carried in hidden fields and continued once the password is set.
	Pending pendingSignIn
}

// pendingSignIn is a sign-in on the sign-in host: an MCP authorization (RequestID) or a
// host's (Host, Path, Nonce). The sign-in host rechecks it; here it is only bounded.
type pendingSignIn struct {
	RequestID, Host, Path, Nonce string
}

// maxPendingField bounds each field; the longest is a path, bounded the same by the sign-in host.
const maxPendingField = 2048

func readPending(v url.Values) pendingSignIn {
	get := func(k string) string {
		if s := v.Get(k); len(s) <= maxPendingField {
			return s
		}
		return ""
	}
	if id := get("request_id"); id != "" {
		return pendingSignIn{RequestID: id}
	}
	p := pendingSignIn{Host: get("host"), Path: get("path"), Nonce: get("nonce")}
	if p.Host == "" || p.Nonce == "" {
		return pendingSignIn{}
	}
	return p
}

// next is where the browser goes once the password is set: the sign-in it left, name filled in, or "".
func (s *server) next(p pendingSignIn, login string) string {
	q := url.Values{"login": {login}, "notice": {"recovered"}}
	switch {
	case p.RequestID != "":
		return strings.TrimSuffix(s.o.SignInURL, signin.PathSignIn) + oauth.PathConsent + "?" + q.Encode()
	case p.Host != "":
		q.Set("host", p.Host)
		q.Set("path", p.Path)
		q.Set("nonce", p.Nonce)
		return s.o.SignInURL + "?" + q.Encode()
	}
	return ""
}

func (s *server) recoverPage(w http.ResponseWriter, r *http.Request) {
	s.renderRecover(w, r, http.StatusOK, recoverPageData{Pending: readPending(r.URL.Query())})
}

func (s *server) renderRecover(w http.ResponseWriter, r *http.Request, status int, d recoverPageData) {
	d.base = s.base()
	d.MinLength = s.d.Users.MinPasswordLength()
	d.MaxLength = user.MaxPasswordLength
	// Browsers hold the submission to form-action through redirects, and they end on the sign-in host.
	w.Header().Set("Content-Security-Policy", s.recoverCSP)
	s.render(w, r, status, "recover", d)
}

// recover: wrong codes slow the next attempt as wrong passwords do, counted per person and per address. Nobody is signed in by it.
func (s *server) recover(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		s.message(w, r, http.StatusBadRequest, "bad-form")
		return
	}
	f := r.PostForm
	d := recoverPageData{Login: strings.TrimSpace(f.Get("login")), Pending: readPending(f)}
	refuse := func(status int, why string) {
		d.Err = why
		s.renderRecover(w, r, status, d)
	}
	if d.Login == "" || f.Get("code") == "" {
		refuse(http.StatusUnprocessableEntity, "missing")
		return
	}
	if f.Get("password") != f.Get("confirm") {
		refuse(http.StatusUnprocessableEntity, "mismatch")
		return
	}
	account := s.d.Users.AccountKey(r.Context(), d.Login)
	attempt, wait := ratelimit.BeginPair(r.Context(), s.passwordDelay, account, s.addressDelay, ratelimit.IPKey(r))
	if wait > 0 {
		w.Header().Set("Retry-After", ratelimit.RetryAfter(wait))
		d.Seconds = max(1, int((wait+time.Second-1)/time.Second))
		refuse(http.StatusTooManyRequests, "wait")
		return
	}
	_, err := s.d.Users.Recover(r.Context(), d.Login, f.Get("code"), f.Get("password"))
	if errors.Is(err, user.ErrBadRecoveryCode) {
		attempt.Failed()
	} else {
		attempt.Done()
	}
	switch {
	case errors.Is(err, user.ErrBadRecoveryCode):
		refuse(http.StatusUnprocessableEntity, "wrong")
		return
	case errors.Is(err, user.ErrWeakPassword):
		refuse(http.StatusUnprocessableEntity, "weak")
		return
	case errors.Is(err, user.ErrBusy):
		s.busy(w, r)
		return
	case err != nil:
		s.fail(w, r, "recover", err)
		return
	}
	s.passwordDelay.Reset(account)
	if to := s.next(d.Pending, d.Login); to != "" {
		http.Redirect(w, r, to, http.StatusSeeOther)
		return
	}
	s.done(w, r, "password-recovered")
}
