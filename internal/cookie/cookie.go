// Package cookie sets host-only __Host- cookies, so script on a sibling artifact
// host cannot plant one with Domain=<base>. Plain http cannot use the prefix.
package cookie

import (
	"net/http"
	"time"
)

// Insecure drops Secure and the __Host- prefix, for plain http on this machine.
type Host struct {
	Insecure bool
}

func (h Host) Name(base string) string {
	if h.Insecure {
		return base
	}
	return "__Host-" + base
}

func (h Host) Get(r *http.Request, base string) string {
	if ck, err := r.Cookie(h.Name(base)); err == nil {
		return ck.Value
	}
	return ""
}

// Set truncates ttl to whole seconds; under a second deletes the cookie.
func (h Host) Set(w http.ResponseWriter, base, value string, ttl time.Duration) {
	maxAge := int(ttl / time.Second)
	if maxAge <= 0 {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name:     h.Name(base),
		Value:    value,
		Path:     "/", // required by the __Host- prefix
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   !h.Insecure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h Host) Delete(w http.ResponseWriter, base string) {
	h.Set(w, base, "", -1)
}
