package account

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/user"
)

type linkPageData struct {
	base
	Purpose   string
	For       *user.User // nil for setup
	MinLength int
	MaxLength int
	// What the person typed for the first admin, kept across a refusal.
	NewHandle, Name, Email string
	// Password is kept across a refusal of another field; Suggestion is a handle that would do, made from what was typed.
	Password   string
	Suggestion string
	Err        map[string]string
}

// setLinkCookie: "" drops it. The __Host- prefix keeps script on an artifact host from planting another person's link.
func (s *server) setLinkCookie(w http.ResponseWriter, token string) {
	if token == "" {
		s.cookies.Delete(w, linkCookie)
		return
	}
	s.cookies.Set(w, linkCookie, token, linkCookieTTL)
}

func (s *server) linkToken(r *http.Request) string {
	if token := s.cookies.Get(r, linkCookie); user.IsLinkToken(token) {
		return token
	}
	return ""
}

// linkFormToken ties a link's form to the page that link opened: the cookie goes with every request to this host, whoever wrote the form.
func linkFormToken(token string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("kazari account link form"))
	return hex.EncodeToString(mac.Sum(nil))
}

// openLink: when ok is false it has answered (invalid link, or the address has to wait).
func (s *server) openLink(w http.ResponseWriter, r *http.Request, purpose user.Purpose) (string, *user.User, bool) {
	attempt, d := s.linkDelay.Begin(ratelimit.IPKey(r))
	if d > 0 {
		s.linkDelay.Refused(r.Context())
		s.wait(w, r, d)
		return "", nil, false
	}
	token := s.linkToken(r)
	if token == "" {
		attempt.Done()
		s.message(w, r, http.StatusNotFound, "link-invalid")
		return "", nil, false
	}
	l, u, err := s.d.Users.Link(r.Context(), token)
	if errors.Is(err, user.ErrLinkNotFound) || errors.Is(err, user.ErrSetupDone) {
		s.linkFailed(w, r, attempt)
		return "", nil, false
	}
	attempt.Done()
	if err != nil {
		s.fail(w, r, "load link", err)
		return "", nil, false
	}
	if l.Purpose != purpose {
		s.message(w, r, http.StatusNotFound, "link-invalid")
		return "", nil, false
	}
	return token, u, true
}

// linkFailed counts a bad token against the address and drops the cookie so a reload does not count again.
func (s *server) linkFailed(w http.ResponseWriter, r *http.Request, attempt ratelimit.Attempt) {
	attempt.Failed()
	s.setLinkCookie(w, "")
	s.message(w, r, http.StatusNotFound, "link-invalid")
}

// linkPage with the token in the address only moves it into the cookie and redirects, so
// the token is in no address bar, history or Referer and a chat preview fetch changes
// nothing.
func (s *server) linkPage(purpose user.Purpose) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if q := r.URL.Query(); q.Has("token") {
			token := q.Get("token")
			if !user.IsLinkToken(token) {
				s.message(w, r, http.StatusNotFound, "link-invalid")
				return
			}
			s.setLinkCookie(w, token)
			http.Redirect(w, r, Prefix+string(purpose), http.StatusSeeOther)
			return
		}
		token, u, ok := s.openLink(w, r, purpose)
		if !ok {
			return
		}
		s.renderLink(w, r, http.StatusOK, purpose, token, u, linkPageData{})
	}
}

func (s *server) renderLink(w http.ResponseWriter, r *http.Request, status int, purpose user.Purpose, token string, u *user.User, d linkPageData) {
	d.base = s.base()
	d.FormToken = linkFormToken(token)
	d.Purpose = string(purpose)
	d.For = u
	d.MinLength = s.d.Users.MinPasswordLength()
	d.MaxLength = user.MaxPasswordLength
	// Browsers hold a submission to form-action through redirects, and this form's ends on the sign-in host.
	w.Header().Set("Content-Security-Policy", s.linkCSP)
	s.render(w, r, status, "link", d)
}

// redeemLink sets the password (creating the first admin for a setup link) and signs the
// person in through the sign-in host so every host shares it. Every field is checked
// first, so one answer names every mistake.
func (s *server) redeemLink(purpose user.Purpose) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		if err := r.ParseForm(); err != nil {
			s.message(w, r, http.StatusBadRequest, "bad-form")
			return
		}
		f := r.PostForm
		// Before the link is looked up or anything is counted. Without a
		// cookie there is no link, which openLink answers.
		open := s.linkToken(r)
		if open != "" && !hmac.Equal([]byte(f.Get(formTokenField)), []byte(linkFormToken(open))) {
			s.message(w, r, http.StatusForbidden, "link-forbidden")
			return
		}
		// A form its link's page wrote, sent after the cookie expired: the link may still work.
		if open == "" && f.Get(formTokenField) != "" {
			s.message(w, r, http.StatusForbidden, "link-form-expired")
			return
		}
		token, u, ok := s.openLink(w, r, purpose)
		if !ok {
			return
		}
		d := linkPageData{NewHandle: strings.TrimSpace(f.Get("handle")), Name: strings.TrimSpace(f.Get("name")), Email: strings.TrimSpace(f.Get("email"))}
		password := f.Get("password")
		errs := map[string]string{}
		if purpose == user.PurposeSetup && user.ValidateHandle(d.NewHandle) != nil {
			errs["handle"] = "invalid"
		}
		if n := utf8.RuneCountInString(password); n < s.d.Users.MinPasswordLength() || n > user.MaxPasswordLength {
			errs["password"] = "weak"
		} else if password != f.Get("confirm") {
			errs["confirm"] = "mismatch"
		}
		refuse := func(errs map[string]string) {
			d.Err = errs
			if errs["handle"] != "" {
				d.Suggestion = user.SuggestHandle(d.NewHandle)
				if d.Suggestion == "" {
					d.Suggestion = user.SuggestHandle(d.Name)
				}
			}
			if errs["password"] == "" && errs["confirm"] == "" {
				d.Password = password
			}
			s.renderLink(w, r, http.StatusUnprocessableEntity, purpose, token, u, d)
		}
		if len(errs) > 0 {
			refuse(errs)
			return
		}
		redeemed, err := s.d.Users.Redeem(r.Context(), token, user.RedeemRequest{
			Password: password, Handle: d.NewHandle, Email: d.Email, DisplayName: d.Name,
		})
		switch {
		case errors.Is(err, user.ErrWeakPassword):
			refuse(map[string]string{"password": "weak"})
			return
		case errors.Is(err, user.ErrInvalidHandle):
			refuse(map[string]string{"handle": "invalid"})
			return
		case errors.Is(err, user.ErrBusy):
			s.busy(w, r)
			return
		case errors.Is(err, user.ErrLinkNotFound), errors.Is(err, user.ErrSetupDone):
			// Lost a race for the link since it was opened above.
			attempt, _ := s.linkDelay.Begin(ratelimit.IPKey(r))
			s.linkFailed(w, r, attempt)
			return
		case err != nil:
			s.fail(w, r, "redeem link", err)
			return
		}
		s.setLinkCookie(w, "")
		// The password is set whatever follows: without the handoff the
		// next page asks for it.
		s.sess.SetFlash(w, "welcome")
		if err := s.sess.Handoff(r.Context(), w, r, redeemed.Handle, Prefix); err != nil {
			s.log.ErrorContext(r.Context(), "account: sign in after link", "err", err)
			s.done(w, r, "password-set")
		}
	}
}
