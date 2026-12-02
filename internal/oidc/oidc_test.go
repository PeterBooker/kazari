package oidc_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/oidc"
)

const (
	clientID = "kazari-test"
	verifier = "the-pkce-verifier-the-pkce-verifier-0123456789"
	nonce    = "nonce-123"
)

type fakeOP struct {
	srv *httptest.Server
	key *rsa.PrivateKey

	mu              sync.Mutex
	discoveryIssuer string // "" = the server URL
	down            bool   // discovery answers 503
	claims          map[string]any
	signer          *rsa.PrivateKey
	keysHeld        chan struct{} // non-nil: the key endpoint answers once it is closed
	// issued is the refresh token a code exchange returns; "" returns none.
	issued string
	// refresh answers a refresh: the old token maps to the new one, "" to
	// keep the old one, and gone tokens get invalid_grant. Others get a 503.
	refresh map[string]string
	gone    map[string]bool
}

func newFakeOP(t *testing.T) *fakeOP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	op := &fakeOP{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		op.mu.Lock()
		iss, down := op.discoveryIssuer, op.down
		op.mu.Unlock()
		if down {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		if iss == "" {
			iss = op.srv.URL
		}
		writeJSON(w, map[string]any{
			"issuer":                                iss,
			"authorization_endpoint":                op.srv.URL + "/authorize",
			"token_endpoint":                        op.srv.URL + "/token",
			"jwks_uri":                              op.srv.URL + "/jwks",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		op.mu.Lock()
		held := op.keysHeld
		op.mu.Unlock()
		if held != nil {
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		pub := op.key.PublicKey
		writeJSON(w, map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "test", "use": "sig", "alg": "RS256",
			"n": b64(pub.N.Bytes()),
			"e": b64(big.NewInt(int64(pub.E)).Bytes()),
		}}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not used", http.StatusNotImplemented)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		user, _, _ := r.BasicAuth()
		if r.PostForm.Get("client_id") != clientID && user != clientID {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]string{"error": "invalid_client"})
			return
		}
		if r.PostForm.Get("grant_type") == "refresh_token" {
			op.answerRefresh(w, r.PostForm.Get("refresh_token"))
			return
		}
		if r.PostForm.Get("code") != "good-code" || r.PostForm.Get("code_verifier") != verifier {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		op.mu.Lock()
		claims, signer, issued := op.claims, op.signer, op.issued
		op.mu.Unlock()
		if signer == nil {
			signer = op.key
		}
		resp := map[string]any{
			"access_token": "upstream-access", "token_type": "Bearer", "expires_in": 3600,
			"id_token": signJWT(t, signer, claims),
		}
		if issued != "" {
			resp["refresh_token"] = issued
		}
		writeJSON(w, resp)
	})
	op.srv = httptest.NewServer(mux)
	t.Cleanup(op.srv.Close)
	return op
}

func (op *fakeOP) answerRefresh(w http.ResponseWriter, token string) {
	op.mu.Lock()
	next, known := op.refresh[token]
	gone := op.gone[token]
	op.mu.Unlock()
	switch {
	case gone:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant", "error_description": "AADSTS50057: account disabled"})
	case !known:
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	default:
		resp := map[string]any{"access_token": "upstream-access-2", "token_type": "Bearer", "expires_in": 3600}
		if next != "" {
			resp["refresh_token"] = next
		}
		writeJSON(w, resp)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func signJWT(t *testing.T, key *rsa.PrivateKey, claims map[string]any) string {
	t.Helper()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "test", "typ": "JWT"})
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Error(err)
	}
	input := b64(header) + "." + b64(payload)
	h := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		t.Error(err)
	}
	return input + "." + b64(sig)
}

func (op *fakeOP) baseClaims() map[string]any {
	now := time.Now()
	return map[string]any{
		"iss":            op.srv.URL,
		"sub":            "user-1",
		"aud":            clientID,
		"exp":            now.Add(time.Hour).Unix(),
		"iat":            now.Unix(),
		"nonce":          nonce,
		"email":          "alice@example.com",
		"email_verified": true,
		"name":           "Alice",
	}
}

func (op *fakeOP) provider(t *testing.T) *oidc.Provider {
	t.Helper()
	p, err := oidc.New(context.Background(), oidc.Config{
		Issuer:      op.srv.URL,
		ClientID:    clientID,
		RedirectURL: "https://mcp.art.example/oauth/callback",
		HTTPClient:  op.srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExchange(t *testing.T) {
	op := newFakeOP(t)
	p := op.provider(t)
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		edit     func(c map[string]any)
		signer   *rsa.PrivateKey
		code     string
		verifier string
		nonce    string
		want     auth.Identity
		wantErr  string
	}{
		{name: "good", want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Email: "alice@example.com", EmailVerified: true, Name: "Alice"}},
		{name: "audience list", edit: func(c map[string]any) { c["aud"] = []string{"other", clientID} },
			want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Email: "alice@example.com", EmailVerified: true, Name: "Alice"}},
		{name: "email_verified string true", edit: func(c map[string]any) { c["email_verified"] = "true" },
			want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Email: "alice@example.com", EmailVerified: true, Name: "Alice"}},
		{name: "email_verified string false", edit: func(c map[string]any) { c["email_verified"] = "false" },
			want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Email: "alice@example.com", Name: "Alice"}},
		{name: "email_verified false", edit: func(c map[string]any) { c["email_verified"] = false },
			want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Email: "alice@example.com", Name: "Alice"}},
		{name: "email_verified absent", edit: func(c map[string]any) { delete(c, "email_verified") },
			want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Email: "alice@example.com", Name: "Alice"}},
		{name: "preferred_username ignored outside entra", edit: func(c map[string]any) {
			delete(c, "email")
			c["preferred_username"] = "alice@corp.example"
		}, want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Name: "Alice"}},
		{name: "preferred_username without at", edit: func(c map[string]any) {
			delete(c, "email")
			c["preferred_username"] = "alice"
		}, want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Name: "Alice"}},
		{name: "email wins over preferred_username", edit: func(c map[string]any) { c["preferred_username"] = "other@corp.example" },
			want: auth.Identity{Issuer: op.srv.URL, Subject: "user-1", Email: "alice@example.com", EmailVerified: true, Name: "Alice"}},

		{name: "wrong nonce", nonce: "other-nonce", wantErr: "nonce"},
		{name: "missing nonce", edit: func(c map[string]any) { delete(c, "nonce") }, wantErr: "nonce"},
		{name: "wrong audience", edit: func(c map[string]any) { c["aud"] = "someone-else" }, wantErr: "audience"},
		{name: "wrong issuer", edit: func(c map[string]any) { c["iss"] = "https://evil.example" }, wantErr: "issued by a different provider"},
		{name: "expired", edit: func(c map[string]any) { c["exp"] = time.Now().Add(-time.Minute).Unix() }, wantErr: "expired"},
		{name: "foreign signature", signer: other, wantErr: "verify"},
		{name: "wrong code", code: "bad-code", wantErr: "exchange"},
		{name: "wrong verifier", verifier: "another-verifier-another-verifier-0123456789", wantErr: "exchange"},
		{name: "empty code", code: "-", wantErr: "no code"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			claims := op.baseClaims()
			if tt.edit != nil {
				tt.edit(claims)
			}
			op.mu.Lock()
			op.claims, op.signer = claims, tt.signer
			op.mu.Unlock()

			code, v, n := "good-code", verifier, nonce
			if tt.code == "-" {
				code = ""
			} else if tt.code != "" {
				code = tt.code
			}
			if tt.verifier != "" {
				v = tt.verifier
			}
			if tt.nonce != "" {
				n = tt.nonce
			}
			got, err := p.Exchange(context.Background(), code, n, v)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one mentioning %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("identity (-want +got):\n%s", diff)
			}
		})
	}
}

func TestExchangeKeysNotAnswering(t *testing.T) {
	op := newFakeOP(t)
	held := make(chan struct{})
	op.mu.Lock()
	op.claims, op.keysHeld = op.baseClaims(), held
	op.mu.Unlock()
	p, err := oidc.New(t.Context(), oidc.WithTimeout(oidc.Config{
		Issuer:      op.srv.URL,
		ClientID:    clientID,
		RedirectURL: "https://mcp.art.example/oauth/callback",
	}, 50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	done := make(chan error, 1)
	wg.Go(func() {
		_, err := p.Exchange(context.Background(), "good-code", nonce, verifier)
		done <- err
	})
	t.Cleanup(wg.Wait)
	t.Cleanup(func() { close(held) })
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "verify") {
			t.Errorf("Exchange with a key endpoint that does not answer = %v, want a verify error", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("Exchange with a key endpoint that does not answer did not return within 10s")
	}
}

func TestAuthURL(t *testing.T) {
	op := newFakeOP(t)
	p := op.provider(t)
	if p.Issuer() != op.srv.URL {
		t.Errorf("Issuer() = %q", p.Issuer())
	}
	u, err := url.Parse(p.AuthURL("st", "nn", "challenge"))
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Scheme + "://" + u.Host + u.Path; got != op.srv.URL+"/authorize" {
		t.Errorf("endpoint = %s", got)
	}
	want := url.Values{
		"client_id":             {clientID},
		"redirect_uri":          {"https://mcp.art.example/oauth/callback"},
		"response_type":         {"code"},
		"scope":                 {"openid email profile"},
		"state":                 {"st"},
		"nonce":                 {"nn"},
		"code_challenge":        {"challenge"},
		"code_challenge_method": {"S256"},
	}
	if diff := cmp.Diff(want, u.Query()); diff != "" {
		t.Errorf("query (-want +got):\n%s", diff)
	}
}

func (op *fakeOP) offlineProvider(t *testing.T, secret string) *oidc.Provider {
	t.Helper()
	p, err := oidc.New(t.Context(), oidc.Config{
		Issuer:       op.srv.URL,
		ClientID:     clientID,
		ClientSecret: secret,
		RedirectURL:  "https://mcp.art.example/oauth/callback",
		HTTPClient:   op.srv.Client(),
		Offline:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// With Offline, sign-in asks for offline_access and the refresh token comes
// back sealed, never as the provider sent it.
func TestExchangeOffline(t *testing.T) {
	op := newFakeOP(t)
	op.claims, op.issued = op.baseClaims(), "upstream-refresh-1"
	p := op.offlineProvider(t, "client-secret")

	u, err := url.Parse(p.AuthURL("st", "nn", "challenge"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := u.Query().Get("scope"), "openid email profile offline_access"; got != want {
		t.Errorf("AuthURL scope = %q, want %q", got, want)
	}
	if got := u.Query().Get("access_type"); got != "" {
		t.Errorf("AuthURL access_type = %q outside Google, want none", got)
	}

	id, err := p.Exchange(t.Context(), "good-code", nonce, verifier)
	if err != nil {
		t.Fatal(err)
	}
	if id.RefreshToken == "" || strings.Contains(id.RefreshToken, "upstream-refresh-1") {
		t.Errorf("Exchange RefreshToken = %q, want the sealed token", id.RefreshToken)
	}

	// Without Offline no token is kept, even when the provider sends one.
	id, err = op.provider(t).Exchange(t.Context(), "good-code", nonce, verifier)
	if err != nil || id.RefreshToken != "" {
		t.Errorf("Exchange without Offline: RefreshToken = %q, %v; want none", id.RefreshToken, err)
	}
}

func TestCheck(t *testing.T) {
	op := newFakeOP(t)
	op.claims = op.baseClaims()
	op.refresh = map[string]string{"kept": "", "rotated": "rotated-2", "rotated-2": ""}
	op.gone = map[string]bool{"deleted": true}
	p := op.offlineProvider(t, "client-secret")
	sealed := func(t *testing.T, token string) string {
		t.Helper()
		op.mu.Lock()
		op.issued = token
		op.mu.Unlock()
		id, err := p.Exchange(t.Context(), "good-code", nonce, verifier)
		if err != nil {
			t.Fatal(err)
		}
		return id.RefreshToken
	}

	kept := sealed(t, "kept")
	if got, err := p.Check(t.Context(), kept); got != kept || err != nil {
		t.Errorf("Check(kept) = %q, %v; want the same sealed token", got, err)
	}

	rotated := sealed(t, "rotated")
	next, err := p.Check(t.Context(), rotated)
	if err != nil || next == "" || next == rotated {
		t.Fatalf("Check(rotated) = %q, %v; want a new sealed token", next, err)
	}
	// The new token is the rotated one: the provider knows it and keeps it.
	if again, err := p.Check(t.Context(), next); again != next || err != nil {
		t.Errorf("Check(rotated token) = %q, %v; want it kept", again, err)
	}

	got, err := p.Check(t.Context(), sealed(t, "deleted"))
	if !errors.Is(err, auth.ErrIdentityGone) || got != "" || !strings.Contains(err.Error(), "AADSTS50057") {
		t.Errorf("Check(deleted) = %q, %v; want ErrIdentityGone with the provider's description", got, err)
	}

	unknown := sealed(t, "provider-down")
	got, err = p.Check(t.Context(), unknown)
	if err == nil || errors.Is(err, auth.ErrIdentityGone) || got != "" {
		t.Errorf("Check with the provider failing = %q, %v; want an error that is not ErrIdentityGone", got, err)
	}

	// A token sealed under another client secret is dropped without a
	// verdict, as is one that is not a sealed token at all.
	other := op.offlineProvider(t, "rotated-secret")
	for _, tok := range []string{kept, "not-sealed", ""} {
		if got, err := other.Check(t.Context(), tok); got != "" || err != nil {
			t.Errorf("Check(%q) under another secret = %q, %v; want \"\", nil", tok, got, err)
		}
	}
}

func TestNew(t *testing.T) {
	op := newFakeOP(t)
	base := oidc.Config{Issuer: op.srv.URL, ClientID: clientID, RedirectURL: "https://x/cb", HTTPClient: op.srv.Client()}
	tests := []struct {
		name            string
		cfg             func(c *oidc.Config)
		discoveryIssuer string
		wantErr         bool
	}{
		{"ok", func(*oidc.Config) {}, "", false},
		{"missing issuer", func(c *oidc.Config) { c.Issuer = "" }, "", true},
		{"missing client id", func(c *oidc.Config) { c.ClientID = "" }, "", true},
		{"missing redirect", func(c *oidc.Config) { c.RedirectURL = "" }, "", true},
		{"unreachable", func(c *oidc.Config) { c.Issuer = op.srv.URL + "/nothing-here" }, "", true},
		{"issuer mismatch", func(*oidc.Config) {}, "https://elsewhere.example", true},
		{"issuer mismatch allowed for tests", func(c *oidc.Config) { c.InsecureSkipIssuerCheck = true }, "https://elsewhere.example", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			op.mu.Lock()
			op.discoveryIssuer = tt.discoveryIssuer
			op.mu.Unlock()
			cfg := base
			tt.cfg(&cfg)
			_, err := oidc.New(context.Background(), cfg)
			if (err != nil) != tt.wantErr {
				t.Errorf("New err = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestLazy(t *testing.T) {
	op := newFakeOP(t)
	op.mu.Lock()
	op.down = true
	op.mu.Unlock()
	l, err := oidc.NewLazy(oidc.Config{Issuer: op.srv.URL, ClientID: clientID, RedirectURL: "https://x/cb", HTTPClient: op.srv.Client()})
	if err != nil {
		t.Fatalf("NewLazy: %v", err)
	}
	if err := l.Ready(); !errors.Is(err, oidc.ErrUnavailable) {
		t.Errorf("Ready before discovery = %v, want ErrUnavailable", err)
	}
	if err := l.Discover(t.Context()); err == nil {
		t.Fatal("Discover with the provider down = nil, want an error")
	}
	if err := l.Ready(); !errors.Is(err, oidc.ErrUnavailable) || !strings.Contains(err.Error(), "503") {
		t.Errorf("Ready after a failed discovery = %v, want ErrUnavailable with the cause", err)
	}
	if got := l.AuthURL("s", "n", "c"); got != "" {
		t.Errorf("AuthURL before discovery = %q, want empty", got)
	}
	if _, err := l.Exchange(t.Context(), "good-code", nonce, verifier); !errors.Is(err, oidc.ErrUnavailable) {
		t.Errorf("Exchange before discovery = %v, want ErrUnavailable", err)
	}

	op.mu.Lock()
	op.down = false
	op.mu.Unlock()
	if err := l.Discover(t.Context()); err != nil {
		t.Fatalf("Discover with the provider up: %v", err)
	}
	if err := l.Ready(); err != nil {
		t.Errorf("Ready after discovery = %v", err)
	}
	if got := l.AuthURL("s", "n", "c"); !strings.HasPrefix(got, op.srv.URL+"/authorize?") {
		t.Errorf("AuthURL after discovery = %q", got)
	}
}
