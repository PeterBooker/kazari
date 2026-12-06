package oauth_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/oauth"
)

const docID = "https://app.example/client.json"

func document(change func(m map[string]any)) []byte {
	m := map[string]any{
		"client_id":     docID,
		"client_name":   "Example",
		"redirect_uris": []string{"http://127.0.0.1/callback", "https://app.example/cb"},
	}
	if change != nil {
		change(m)
	}
	b, _ := json.Marshal(m)
	return b
}

func with(kv map[string]any) func(m map[string]any) {
	return func(m map[string]any) { maps.Copy(m, kv) }
}

func TestParseDocument(t *testing.T) {
	want := &oauth.Client{ID: docID, Name: "Example", RedirectURIs: []string{"http://127.0.0.1/callback", "https://app.example/cb"}}
	got, err := oauth.ParseDocument(docID, document(nil))
	if err != nil {
		t.Fatalf("ParseDocument(minimal) err = %v", err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ParseDocument(minimal) (-want +got):\n%s", diff)
	}

	tests := []struct {
		name string
		body []byte
		ok   bool
	}{
		{"method none", document(with(map[string]any{"token_endpoint_auth_method": "none"})), true},
		{"methods list is not read", document(with(map[string]any{"token_endpoint_auth_methods_supported": []string{"private_key_jwt"}})), true},
		{"jwks is not read", document(with(map[string]any{"jwks": map[string]any{"keys": []any{map[string]any{"kty": "oct", "k": "c2VjcmV0"}}}})), true},
		{"no client_name", document(func(m map[string]any) { delete(m, "client_name") }), true},
		{"grants this server does not offer", document(with(map[string]any{
			"grant_types": []string{"authorization_code", "urn:ietf:params:oauth:grant-type:jwt-bearer"},
		})), true},
		{"software statement", document(with(map[string]any{"software_statement": "a.b.c"})), true},

		{"not an object", []byte(`["https://app.example/client.json"]`), false},
		{"null", []byte(`null`), false},
		{"trailing data", append(document(nil), []byte(`{}`)...), false},
		{"client_id mismatch", document(with(map[string]any{"client_id": "https://app.example/other.json"})), false},
		{"client_id missing", document(func(m map[string]any) { delete(m, "client_id") }), false},
		{"redirect_uris missing", document(func(m map[string]any) { delete(m, "redirect_uris") }), false},
		{"redirect URI over http", document(with(map[string]any{"redirect_uris": []string{"http://app.example/cb"}})), false},
		{"client_secret", document(with(map[string]any{"client_secret": "s"})), false},
		{"null client_secret", document(with(map[string]any{"client_secret": nil})), false},
		{"client_secret_expires_at", document(with(map[string]any{"client_secret_expires_at": 0})), false},
		{"confidential method", document(with(map[string]any{"token_endpoint_auth_method": "client_secret_basic"})), false},
		{"no authorization_code grant", document(with(map[string]any{"grant_types": []string{"client_credentials"}})), false},
		{"no code response type", document(with(map[string]any{"response_types": []string{"token"}})), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := oauth.ParseDocument(docID, tt.body); (err == nil) != tt.ok {
				t.Errorf("ParseDocument(%s) = %v, want ok %v", tt.body, err, tt.ok)
			}
		})
	}
}

func TestCacheLifetime(t *testing.T) {
	tests := []struct {
		name   string
		header http.Header
		want   time.Duration
	}{
		{"none", http.Header{}, oauth.CIMDDefaultAge},
		{"max-age", http.Header{"Cache-Control": {"max-age=7200"}}, 2 * time.Hour},
		{"public, max-age", http.Header{"Cache-Control": {"public, max-age=7200"}}, 2 * time.Hour},
		{"two fields", http.Header{"Cache-Control": {"public", "Max-Age=7200"}}, 2 * time.Hour},
		{"quoted", http.Header{"Cache-Control": {`max-age="7200"`}}, 2 * time.Hour},
		{"less age", http.Header{"Cache-Control": {"max-age=7200"}, "Age": {"3600"}}, time.Hour},
		{"below the minimum", http.Header{"Cache-Control": {"max-age=60"}}, oauth.CIMDMinAge},
		{"zero", http.Header{"Cache-Control": {"max-age=0"}}, oauth.CIMDMinAge},
		{"older than max-age", http.Header{"Cache-Control": {"max-age=600"}, "Age": {"900"}}, oauth.CIMDMinAge},
		{"above the maximum", http.Header{"Cache-Control": {"max-age=31536000"}}, oauth.CIMDMaxAge},
		{"beyond delta-seconds", http.Header{"Cache-Control": {"max-age=99999999999999999999999"}}, oauth.CIMDMaxAge},
		{"no-store", http.Header{"Cache-Control": {"no-store"}}, oauth.CIMDMinAge},
		{"no-cache with max-age", http.Header{"Cache-Control": {"max-age=7200, no-cache"}}, oauth.CIMDMinAge},
		{"invalid max-age", http.Header{"Cache-Control": {"max-age=soon"}}, oauth.CIMDMinAge},
		{"negative max-age", http.Header{"Cache-Control": {"max-age=-1"}}, oauth.CIMDMinAge},
		{"invalid Age", http.Header{"Cache-Control": {"max-age=7200"}, "Age": {"x"}}, 2 * time.Hour},
		{"Expires alone", http.Header{"Expires": {"Thu, 01 Jan 2099 00:00:00 GMT"}}, oauth.CIMDDefaultAge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := oauth.CacheLifetime(tt.header); got != tt.want {
				t.Errorf("CacheLifetime(%v) = %v, want %v", tt.header, got, tt.want)
			}
		})
	}
}
