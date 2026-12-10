package signin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"maps"
	"net/http"
	"net/url"
	"time"

	"github.com/PeterBooker/kazari/internal/cookie"
)

// NonceTTL is how long a host waits for the sign-in it started to come back; the sign-in page states it.
const NonceTTL = 10 * time.Minute

type Client struct {
	SignInURL string
	// NonceCookie is the cookie name before the __Host- prefix.
	Cookies     cookie.Host
	NonceCookie string
}

// Start reuses the browser's nonce so several tabs can sign in at once.
func (c Client) Start(w http.ResponseWriter, r *http.Request, host, path string, extra url.Values, status int) {
	nonce := c.Nonce(r)
	if len(nonce) != nonceLen {
		var b [32]byte
		_, _ = rand.Read(b[:]) // crypto/rand panics rather than fail
		nonce = base64.RawURLEncoding.EncodeToString(b[:])
	}
	c.Cookies.Set(w, c.NonceCookie, nonce, NonceTTL)
	sum := sha256.Sum256([]byte(nonce))
	q := url.Values{
		"host":  {host},
		"path":  {path},
		"nonce": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}
	maps.Copy(q, extra)
	http.Redirect(w, r, c.SignInURL+"?"+q.Encode(), status)
}

func (c Client) Nonce(r *http.Request) string {
	return c.Cookies.Get(r, c.NonceCookie)
}
