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
	// renewals answers a refresh by its refresh token; one it does not
	// name gets a 503.
	renewals map[string]renewal
}

// renewal is the token endpoint's answer to a refresh: the OAuth error and
// its description with status 400, or status when that is set, or a token
// response with next as its refresh token, none when next is "".
type renewal struct {
	next, err, description string
	status                 int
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
			op.renew(w, r.PostForm.Get("refresh_token"))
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

func (op *fakeOP) renew(w http.ResponseWriter, token string) {
	op.mu.Lock()
	a, known := op.renewals[token]
	op.mu.Unlock()
	switch {
	case !known:
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	case a.err != "":
		status := http.StatusBadRequest
		if a.status != 0 {
			status = a.status
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": a.err, "error_description": a.description})
	case a.status != 0:
		http.Error(w, strings.Repeat("<p>a page, not an answer</p>", 50), a.status)
	default:
		resp := map[string]any{"access_token": "upstream-access-2", "token_type": "Bearer", "expires_in": 3600}
		if a.next != "" {
			resp["refresh_token"] = a.next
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

func (op *fakeOP) offlineProvider(t *testing.T) *oidc.Provider {
	t.Helper()
	p, err := oidc.New(t.Context(), oidc.Config{
		Issuer:       op.srv.URL,
		ClientID:     clientID,
		ClientSecret: "client-secret",
		RedirectURL:  "https://mcp.art.example/oauth/callback",
		HTTPClient:   op.srv.Client(),
		Offline:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// With Offline, sign-in asks for offline_access and hands on the refresh
// token the provider sends; without it, it keeps none.
func TestExchangeOffline(t *testing.T) {
	op := newFakeOP(t)
	op.claims, op.issued = op.baseClaims(), "upstream-refresh-1"
	p := op.offlineProvider(t)

	u, err := url.Parse(p.AuthURL("st", "nn", "challenge"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := u.Query().Get("scope"), "openid email profile offline_access"; got != want {
		t.Errorf("AuthURL scope = %q, want %q", got, want)
	}
	if q := u.Query(); q.Has("access_type") || q.Has("prompt") {
		t.Errorf("AuthURL query = %v, want Google's access_type and prompt for Google only", q)
	}
	id, err := p.Exchange(t.Context(), "good-code", nonce, verifier)
	if err != nil || id.RefreshToken != "upstream-refresh-1" {
		t.Errorf("Exchange with Offline: RefreshToken = %q, %v; want the provider's", id.RefreshToken, err)
	}

	id, err = op.provider(t).Exchange(t.Context(), "good-code", nonce, verifier)
	if err != nil || id.RefreshToken != "" {
		t.Errorf("Exchange without Offline: RefreshToken = %q, %v; want none", id.RefreshToken, err)
	}
}

// toServer sends every request to one test server, whatever host it names.
type toServer struct {
	srv *httptest.Server
}

func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	to, err := url.Parse(t.srv.URL)
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = to.Scheme, to.Host
	return t.srv.Client().Transport.RoundTrip(r)
}

// Google refuses the offline_access scope: it sends a refresh token for
// access_type=offline, and at every sign-in only with the consent prompt.
func TestAuthURLGoogleOffline(t *testing.T) {
	const google = "https://accounts.google.com"
	op := newFakeOP(t)
	op.mu.Lock()
	op.discoveryIssuer = google
	op.mu.Unlock()
	for _, offline := range []bool{true, false} {
		p, err := oidc.New(t.Context(), oidc.Config{
			Issuer: google, ClientID: clientID, RedirectURL: "https://x/cb", Offline: offline,
			HTTPClient: &http.Client{Transport: toServer{op.srv}},
		})
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(p.AuthURL("st", "nn", "challenge"))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		got := []string{q.Get("scope"), q.Get("access_type"), q.Get("prompt")}
		want := []string{"openid email profile", "", ""}
		if offline {
			want = []string{"openid email profile", "offline", "consent"}
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("Google AuthURL with Offline %v: scope, access_type, prompt (-want +got):\n%s", offline, diff)
		}
	}
}

func TestRenew(t *testing.T) {
	// What Entra ID sends for a disabled account, trace ids and all.
	const entra = "AADSTS50057: The user account is disabled.\r\nTrace ID: 0f6e\r\nCorrelation ID: 77aa\r\nTimestamp: 2026-12-03 10:00:00Z"
	op := newFakeOP(t)
	op.renewals = map[string]renewal{
		"kept":        {},
		"rotated":     {next: "rotated-2"},
		"disabled":    {err: "invalid_grant", description: entra},
		"bare":        {err: "invalid_grant"},
		"interaction": {err: "interaction_required", description: "AADSTS50076: multi-factor authentication is required."},
		"consent":     {err: "consent_required", description: "AADSTS65001: consent was withdrawn."},
		"wordy":       {err: "invalid_grant", description: strings.Repeat("é", 400)},
		"bad-secret":  {err: "invalid_client", status: http.StatusUnauthorized, description: "AADSTS7000222: the client secret has expired."},
		"not-allowed": {err: "unauthorized_client"},
		"odd":         {err: "invalid_request", description: "AADSTS9002313: the request is malformed."},
		"overloaded":  {err: "temporarily_unavailable", status: http.StatusServiceUnavailable},
		"throttled":   {status: http.StatusTooManyRequests},
	}
	p := op.offlineProvider(t)
	tests := []struct {
		name       string
		token      string
		want       string // the token to keep
		wantReason string // of a refusal, after the sentinel's text
		wantErr    string // of any other error, a part of it
		wantDown   bool   // and whether it is the provider answering for nobody
	}{
		{name: "kept", token: "kept", want: "kept"},
		{name: "replaced", token: "rotated", want: "rotated-2"},
		{name: "account disabled", token: "disabled", wantReason: "invalid_grant: AADSTS50057: The user account is disabled."},
		{name: "no description", token: "bare", wantReason: "invalid_grant"},
		{name: "interaction required", token: "interaction", wantReason: "interaction_required: AADSTS50076: multi-factor authentication is required."},
		{name: "consent required", token: "consent", wantReason: "consent_required: AADSTS65001: consent was withdrawn."},
		{name: "long description", token: "wordy", wantReason: "invalid_grant: " + strings.Repeat("é", 142)},
		{name: "client secret refused", token: "bad-secret", wantErr: "invalid_client: AADSTS7000222", wantDown: true},
		{name: "client not allowed", token: "not-allowed", wantErr: "unauthorized_client", wantDown: true},
		{name: "provider overloaded", token: "overloaded", wantErr: "temporarily_unavailable", wantDown: true},
		{name: "provider down", token: "unknown", wantErr: "503 Service Unavailable", wantDown: true},
		{name: "provider throttling", token: "throttled", wantErr: "429 Too Many Requests", wantDown: true},
		{name: "an error of this request", token: "odd", wantErr: "the provider answered invalid_request: AADSTS9002313"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := p.Renew(t.Context(), tt.token)
			switch {
			case tt.wantReason != "":
				if want := auth.ErrIdentityRefused.Error() + ": " + tt.wantReason; !errors.Is(err, auth.ErrIdentityRefused) || err.Error() != want {
					t.Errorf("Renew(%q) err = %v, want ErrIdentityRefused reading %q", tt.token, err, want)
				}
			case tt.wantErr != "":
				if err == nil || errors.Is(err, auth.ErrIdentityRefused) || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Renew(%q) err = %v, want an error with %q that is not ErrIdentityRefused", tt.token, err, tt.wantErr)
				}
				if got := errors.Is(err, auth.ErrIdentityProviderDown); got != tt.wantDown {
					t.Errorf("Renew(%q) err = %v: ErrIdentityProviderDown is %v, want %v", tt.token, err, got, tt.wantDown)
				}
				// The provider's page stays out of the error.
				if err != nil && strings.Contains(err.Error(), "a page, not an answer") {
					t.Errorf("Renew(%q) err = %v, want it without the response's body", tt.token, err)
				}
			case err != nil:
				t.Errorf("Renew(%q): %v", tt.token, err)
			}
			if got != tt.want {
				t.Errorf("Renew(%q) = %q, want %q", tt.token, got, tt.want)
			}
		})
	}
}

// A provider that cannot be reached answers for nobody.
func TestRenewUnreachable(t *testing.T) {
	op := newFakeOP(t)
	p := op.offlineProvider(t)
	op.srv.Close()
	if _, err := p.Renew(t.Context(), "kept"); !errors.Is(err, auth.ErrIdentityProviderDown) {
		t.Errorf("Renew with the provider gone: err = %v, want ErrIdentityProviderDown", err)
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
	if _, err := l.Renew(t.Context(), "refresh-token"); !errors.Is(err, oidc.ErrUnavailable) || !errors.Is(err, auth.ErrIdentityProviderDown) {
		t.Errorf("Renew before discovery = %v, want ErrUnavailable as an ErrIdentityProviderDown", err)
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
