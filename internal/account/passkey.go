package account

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/PeterBooker/kazari/internal/passkey"
	"github.com/PeterBooker/kazari/internal/user"
)

// addPasskey requires confirmation: a session alone adds no way to sign in.
func (s *server) addPasskey(w http.ResponseWriter, r *http.Request, v visit) {
	f := r.PostForm
	name := strings.TrimSpace(f.Get("name"))
	if s.refused(w, r, v, "passkey-confirm", accountPageData{PasskeyName: name}) {
		return
	}
	refuse := func(status int, why string) {
		s.renderAccount(w, r, status, v, accountPageData{Err: map[string]string{"passkey": why}, PasskeyName: name})
	}
	_, err := s.d.Passkeys.Register(r.Context(), v.user, f.Get("passkey_token"), f.Get("passkey"), name)
	switch {
	case errors.Is(err, passkey.ErrExpired), errors.Is(err, user.ErrPasskeyStale):
		refuse(http.StatusBadRequest, "expired")
	case errors.Is(err, passkey.ErrRejected):
		refuse(http.StatusUnprocessableEntity, "rejected")
	case errors.Is(err, user.ErrPasskeyExists):
		refuse(http.StatusConflict, "exists")
	case errors.Is(err, user.ErrTooManyPasskeys):
		refuse(http.StatusForbidden, "too-many")
	case err != nil:
		s.fail(w, r, "add passkey", err)
	default:
		s.done(w, r, "passkey-added")
	}
}

// removePasskey: another person's, like a missing one, is not found. A session opened
// with an API key removes none, since no key does.
func (s *server) removePasskey(w http.ResponseWriter, r *http.Request, v visit) {
	if v.sess.KeyPrefix != "" {
		s.renderAccount(w, r, http.StatusForbidden, v, accountPageData{Err: map[string]string{"passkey": "key-session"}})
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.message(w, r, http.StatusNotFound, "not-found")
		return
	}
	err = s.d.Users.RemovePasskey(r.Context(), v.user.Handle, id)
	switch {
	case errors.Is(err, user.ErrPasskeyNotFound):
		s.message(w, r, http.StatusNotFound, "not-found")
	case err != nil:
		s.fail(w, r, "remove passkey", err)
	default:
		s.done(w, r, "passkey-removed")
	}
}
