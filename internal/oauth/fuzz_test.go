package oauth_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/oauth"
)

func FuzzParseDocument(f *testing.F) {
	f.Add(docID, document(nil))
	f.Add(docID, document(with(map[string]any{"client_secret": "s"})))
	f.Add(docID, []byte(`{"client_id":"https://app.example/client.json","client_name":"x","redirect_uris":["https://a.example/cb"],"jwks":{"keys":[1]}}`))
	f.Add("https://other.example/c", document(nil))
	f.Add(docID, []byte(`null`))
	f.Fuzz(func(t *testing.T, id string, body []byte) {
		c, err := oauth.ParseDocument(id, body)
		if err != nil {
			if c != nil {
				t.Errorf("ParseDocument(%q, %q) = %+v with error %v; want nil", id, body, c, err)
			}
			return
		}
		if c.ID != id {
			t.Errorf("ParseDocument(%q, %q) = client %q, want the URL it was fetched from", id, body, c.ID)
		}
		if c.Name != strings.TrimSpace(c.Name) {
			t.Errorf("ParseDocument(%q, %q) = name %q, want it trimmed", id, body, c.Name)
		}
		if len(c.RedirectURIs) == 0 {
			t.Errorf("ParseDocument(%q, %q) = no redirect URIs", id, body)
		}
		for _, r := range c.RedirectURIs {
			u, err := url.Parse(r)
			if err != nil || !(u.Scheme == "https" || u.Scheme == "http" && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, u.Hostname())) {
				t.Errorf("ParseDocument(%q, %q) accepted redirect URI %q", id, body, r)
			}
		}
		if again, err := oauth.ParseDocument(id, body); err != nil || again.Name != c.Name || !slices.Equal(again.RedirectURIs, c.RedirectURIs) {
			t.Errorf("ParseDocument(%q, %q) twice = %+v, %v; want %+v", id, body, again, err, c)
		}
	})
}

func FuzzCacheLifetime(f *testing.F) {
	for _, cc := range []string{"", "max-age=7200", "public, max-age=60", `max-age="3600"`, "no-store", "max-age=-1",
		"max-age=99999999999999999999", "Max-Age=86401", "max-age", "=,=,", "no-cache=\"set-cookie\", max-age=600"} {
		f.Add(cc, "")
		f.Add(cc, "120")
	}
	f.Fuzz(func(t *testing.T, cacheControl, age string) {
		h := http.Header{}
		if cacheControl != "" {
			h.Set("Cache-Control", cacheControl)
		}
		if age != "" {
			h.Set("Age", age)
		}
		got := oauth.CacheLifetime(h)
		if got < oauth.CIMDMinAge || got > oauth.CIMDMaxAge {
			t.Errorf("CacheLifetime(Cache-Control %q, Age %q) = %v, want between %v and %v", cacheControl, age, got, oauth.CIMDMinAge, oauth.CIMDMaxAge)
		}
		if again := oauth.CacheLifetime(h); again != got {
			t.Errorf("CacheLifetime(Cache-Control %q, Age %q) = %v, then %v", cacheControl, age, got, again)
		}
	})
}
