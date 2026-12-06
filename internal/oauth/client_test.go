package oauth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/oauth"
)

type metadataServer struct {
	srv *httptest.Server

	mu          sync.Mutex
	fetches     int
	name        string
	clientID    string // "" = the document's own URL
	grantTypes  []string
	contentType string
	status      int
	header      http.Header    // set on every answer
	extra       map[string]any // more members of the document
}

func newMetadataServer(t *testing.T) *metadataServer {
	t.Helper()
	m := &metadataServer{
		name: "Claude Code",
		// As claude.ai's document lists them: a grant Kazari does not offer is no reason to refuse.
		grantTypes:  []string{"authorization_code", "refresh_token", "urn:ietf:params:oauth:grant-type:jwt-bearer"},
		contentType: "application/json",
		status:      http.StatusOK,
	}
	m.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.fetches++
		id := m.clientID
		if id == "" {
			id = m.srv.URL + r.URL.Path
		}
		maps.Copy(w.Header(), m.header)
		w.Header().Set("Content-Type", m.contentType)
		w.WriteHeader(m.status)
		doc := map[string]any{
			"client_id":                  id,
			"client_name":                m.name,
			"redirect_uris":              []string{"http://localhost/callback", "http://127.0.0.1/callback"},
			"grant_types":                m.grantTypes,
			"response_types":             []string{"code"},
			"token_endpoint_auth_method": "none",
		}
		maps.Copy(doc, m.extra)
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *metadataServer) set(f func(m *metadataServer)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f(m)
}

func (m *metadataServer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fetches
}

func TestClientMetadataDocument(t *testing.T) {
	ctx := context.Background()
	meta := newMetadataServer(t)
	e := newEnv(t, envOptions{httpClient: meta.srv.Client()})
	clientID := meta.srv.URL + "/client.json"
	p := newPKCE("cimd")
	authorize := func() *http.Response {
		t.Helper()
		resp, _ := e.get("/oauth/authorize?" + authorizeParams(clientID, "http://127.0.0.1:43210/callback", "", p).Encode())
		return resp
	}

	if loc := location(t, authorize()); loc.Host != "idp.example" {
		t.Fatalf("authorize redirected to %s", loc)
	}
	if n := meta.count(); n != 1 {
		t.Errorf("fetches = %d, want 1", n)
	}
	c, err := e.store.GetClient(ctx, clientID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "Claude Code" || c.FetchedAt == nil || !c.FetchedAt.Equal(t0) {
		t.Errorf("cached client = %+v", c)
	}

	e.clock.Advance(30 * time.Minute)
	location(t, authorize())
	if n := meta.count(); n != 1 {
		t.Errorf("fetches after 30m = %d, want 1", n)
	}

	meta.set(func(m *metadataServer) { m.name = "Claude Code 2" })
	e.clock.Advance(31 * time.Minute)
	location(t, authorize())
	if n := meta.count(); n != 2 {
		t.Errorf("fetches after 61m = %d, want 2", n)
	}
	c, err = e.store.GetClient(ctx, clientID)
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "Claude Code 2" || !c.FetchedAt.Equal(e.clock.Now()) || !c.CreatedAt.Equal(t0) {
		t.Errorf("refreshed client = %+v", c)
	}

	page := e.signIn(authorizeParams(clientID, "http://localhost:5555/callback", "", p))
	if !strings.Contains(page, "Claude Code 2") {
		t.Errorf("consent page does not name the client:\n%s", page)
	}
	code := e.approve(nil)
	if tr := e.exchange(clientID, "http://localhost:5555/callback", code, p); tr.status != http.StatusOK {
		t.Errorf("exchange = %d %s", tr.status, tr.Error)
	}
}

func TestClientMetadataDocumentFailures(t *testing.T) {
	tests := []struct {
		name  string
		setup func(m *metadataServer)
		path  string
	}{
		{"client_id mismatch", func(m *metadataServer) { m.clientID = "https://other.example/client.json" }, "/client.json"},
		{"not found", func(m *metadataServer) { m.status = http.StatusNotFound }, "/client.json"},
		{"not json", func(m *metadataServer) { m.contentType = "text/html" }, "/client.json"},
		{"redirect", func(m *metadataServer) { m.status = http.StatusFound }, "/client.json"},
		{"no authorization_code grant", func(m *metadataServer) { m.grantTypes = []string{"client_credentials"} }, "/client.json"},
		{"larger than 5 KiB", func(m *metadataServer) {
			m.extra = map[string]any{"client_uri": "https://app.example/" + strings.Repeat("a", oauth.CIMDMaxBytes)}
		}, "/client.json"},
		{"client secret", func(m *metadataServer) { m.extra = map[string]any{"client_secret": "s"} }, "/client.json"},
		{"gone", func(m *metadataServer) { m.status = http.StatusGone }, "/client.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta := newMetadataServer(t)
			meta.set(tt.setup)
			e := newEnv(t, envOptions{httpClient: meta.srv.Client()})
			q := authorizeParams(meta.srv.URL+tt.path, "http://127.0.0.1/callback", "", newPKCE("v"))
			resp, body := e.get("/oauth/authorize?" + q.Encode())
			if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Location") != "" {
				t.Errorf("status = %d, Location %q: %s", resp.StatusCode, resp.Header.Get("Location"), body)
			}
		})
	}

	t.Run("token endpoint rejects unfetched client", func(t *testing.T) {
		meta := newMetadataServer(t)
		e := newEnv(t, envOptions{httpClient: meta.srv.Client()})
		tr := e.token(map[string][]string{"grant_type": {"refresh_token"}, "client_id": {meta.srv.URL + "/c.json"}, "refresh_token": {"x"}})
		if tr.status != http.StatusUnauthorized || tr.Error != "invalid_client" {
			t.Errorf("token = %d %q, want 401 invalid_client", tr.status, tr.Error)
		}
	})
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestClientMetadataDocumentLongID(t *testing.T) {
	meta := newMetadataServer(t)
	e := newEnv(t, envOptions{httpClient: meta.srv.Client()})
	clientID := meta.srv.URL + "/" + strings.Repeat("a", 2048)
	resp, body := e.get("/oauth/authorize?" + authorizeParams(clientID, "http://127.0.0.1:43210/callback", "", newPKCE("cimd")).Encode())
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "too long") {
		t.Errorf("status = %d, want 400 naming the length: %s", resp.StatusCode, body)
	}
	if n := meta.count(); n != 0 {
		t.Errorf("fetches = %d, want 0", n)
	}
}

func TestClientMetadataDocumentAtClientLimit(t *testing.T) {
	ctx := context.Background()
	meta := newMetadataServer(t)
	e := newEnv(t, envOptions{httpClient: meta.srv.Client(), maxUnusedClients: 1})
	authorize := func(clientID string) (*http.Response, string) {
		t.Helper()
		return e.get("/oauth/authorize?" + authorizeParams(clientID, "http://127.0.0.1:43210/callback", "", newPKCE("cimd")).Encode())
	}

	known := meta.srv.URL + "/known.json"
	if resp, body := authorize(known); resp.StatusCode != http.StatusFound {
		t.Fatalf("first client: status %d: %s", resp.StatusCode, body)
	}
	other := meta.srv.URL + "/other.json"
	resp, body := authorize(other)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("new client at the limit: status = %d, want 503: %s", resp.StatusCode, body)
	}
	if _, err := e.store.GetClient(ctx, other); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("GetClient(other) err = %v, want ErrNotFound", err)
	}

	e.clock.Advance(2 * time.Hour)
	if resp, body := authorize(known); resp.StatusCode != http.StatusFound {
		t.Errorf("refresh at the limit: status %d: %s", resp.StatusCode, body)
	}
	if n := meta.count(); n != 3 {
		t.Errorf("fetches = %d, want 3", n)
	}
}

func TestDefaultHTTPClientRefusesLocalAddresses(t *testing.T) {
	meta := newMetadataServer(t)
	var logs lockedBuffer
	e := newEnv(t, envOptions{logger: slog.New(slog.NewTextHandler(&logs, nil))})
	q := authorizeParams(meta.srv.URL+"/client.json", "http://127.0.0.1/callback", "", newPKCE("v"))
	resp, _ := e.get("/oauth/authorize?" + q.Encode())
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
	if meta.count() != 0 {
		t.Errorf("metadata server was reached %d times", meta.count())
	}
	if !strings.Contains(logs.String(), "not a public address") {
		t.Errorf("log does not explain the refusal:\n%s", logs.String())
	}
}

func (e *env) metadataFlow(clientID string) tokenResult {
	e.t.Helper()
	const redirect = "http://127.0.0.1:43210/callback"
	p := newPKCE("cimd")
	e.signIn(authorizeParams(clientID, redirect, "", p))
	tr := e.exchange(clientID, redirect, e.approve(nil), p)
	if tr.status != http.StatusOK {
		e.t.Fatalf("exchange: %d %s: %s", tr.status, tr.Error, tr.ErrorDescription)
	}
	return tr
}

func (e *env) authorizeClient(clientID string) (*http.Response, string) {
	e.t.Helper()
	return e.get("/oauth/authorize?" + authorizeParams(clientID, "http://127.0.0.1:43210/callback", "", newPKCE("cimd")).Encode())
}

func TestClientMetadataDocumentCacheControl(t *testing.T) {
	ctx := context.Background()
	meta := newMetadataServer(t)
	meta.set(func(m *metadataServer) { m.header = http.Header{"Cache-Control": {"public, max-age=7200"}} })
	e := newEnv(t, envOptions{httpClient: meta.srv.Client()})
	clientID := meta.srv.URL + "/client.json"

	steps := []struct {
		advance time.Duration
		fetches int
	}{{0, 1}, {90 * time.Minute, 1}, {31 * time.Minute, 2}}
	for _, st := range steps {
		e.clock.Advance(st.advance)
		if resp, body := e.authorizeClient(clientID); resp.StatusCode != http.StatusFound {
			t.Fatalf("authorize at %v: status %d: %s", e.clock.Now().Sub(t0), resp.StatusCode, body)
		}
		if n := meta.count(); n != st.fetches {
			t.Errorf("fetches at %v = %d, want %d", e.clock.Now().Sub(t0), n, st.fetches)
		}
	}
	c, err := e.store.GetClient(ctx, clientID)
	if err != nil {
		t.Fatal(err)
	}
	if want := e.clock.Now().Add(2 * time.Hour); c.FreshUntil == nil || !c.FreshUntil.Equal(want) {
		t.Errorf("FreshUntil = %v, want %v", c.FreshUntil, want)
	}
}

func TestClientMetadataDocumentTransientFailure(t *testing.T) {
	ctx := context.Background()
	meta := newMetadataServer(t)
	e := newEnv(t, envOptions{httpClient: meta.srv.Client()})
	clientID := meta.srv.URL + "/client.json"
	if resp, body := e.authorizeClient(clientID); resp.StatusCode != http.StatusFound {
		t.Fatalf("first authorize: status %d: %s", resp.StatusCode, body)
	}

	meta.set(func(m *metadataServer) { m.status = http.StatusServiceUnavailable })
	steps := []struct {
		name    string
		advance time.Duration
		fetches int
	}{
		{"cache time over", 61 * time.Minute, 2},
		{"before the retry", 4 * time.Minute, 2},
		{"at the retry", time.Minute, 3},
	}
	for _, st := range steps {
		e.clock.Advance(st.advance)
		if resp, body := e.authorizeClient(clientID); resp.StatusCode != http.StatusFound {
			t.Errorf("%s: authorize status = %d, want 302 with the document held: %s", st.name, resp.StatusCode, body)
		}
		if n := meta.count(); n != st.fetches {
			t.Errorf("%s: fetches = %d, want %d", st.name, n, st.fetches)
		}
	}

	resp, body := e.authorizeClient(meta.srv.URL + "/new.json")
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "Try again later") {
		t.Errorf("new client during the failure: status = %d, want 503 asking to try again: %s", resp.StatusCode, body)
	}
	if _, err := e.store.GetClient(ctx, meta.srv.URL+"/new.json"); !errors.Is(err, oauth.ErrNotFound) {
		t.Errorf("GetClient(new) err = %v, want ErrNotFound", err)
	}

	meta.set(func(m *metadataServer) { m.status, m.name = http.StatusOK, "Renamed" })
	e.clock.Advance(5 * time.Minute)
	if resp, body := e.authorizeClient(clientID); resp.StatusCode != http.StatusFound {
		t.Fatalf("after recovery: status %d: %s", resp.StatusCode, body)
	}
	if c, err := e.store.GetClient(ctx, clientID); err != nil || c.Name != "Renamed" {
		t.Errorf("client after recovery = %+v, %v; want the new document", c, err)
	}
}

func TestClientMetadataDocumentTokenEndpointRefetches(t *testing.T) {
	tests := []struct {
		name        string
		fail        func(m *metadataServer)
		wantRevoked bool
	}{
		{"client_id mismatch", func(m *metadataServer) { m.clientID = "https://other.example/client.json" }, true},
		{"not found", func(m *metadataServer) { m.status = http.StatusNotFound }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta := newMetadataServer(t)
			e := newEnv(t, envOptions{httpClient: meta.srv.Client()})
			clientID := meta.srv.URL + "/client.json"
			tr := e.metadataFlow(clientID)

			e.clock.Advance(61 * time.Minute)
			meta.set(tt.fail)
			if r := e.refresh(clientID, tr.RefreshToken, ""); r.status != http.StatusUnauthorized || r.Error != "invalid_client" {
				t.Errorf("refresh with a refused document = %d %q, want 401 invalid_client", r.status, r.Error)
			}
			if n := meta.count(); n != 2 {
				t.Errorf("fetches = %d, want 2", n)
			}

			meta.set(func(m *metadataServer) { m.clientID, m.status = "", http.StatusOK })
			r := e.refresh(clientID, tr.RefreshToken, "")
			if tt.wantRevoked {
				if r.Error != "invalid_grant" {
					t.Errorf("refresh after the mismatch = %d %q, want invalid_grant", r.status, r.Error)
				}
				revokes := e.rec.actions(oauth.ActionRevoke)
				if len(revokes) != 1 || revokes[0].Details["reason"] != oauth.ReasonClientMetadata || revokes[0].Details["client_id"] != clientID {
					t.Errorf("oauth.revoke events = %+v, want one with reason %s", revokes, oauth.ReasonClientMetadata)
				}
				return
			}
			if r.status != http.StatusOK {
				t.Errorf("refresh once the document is back = %d %q, want 200", r.status, r.Error)
			}
			if revokes := e.rec.actions(oauth.ActionRevoke); len(revokes) != 0 {
				t.Errorf("oauth.revoke events = %+v, want none", revokes)
			}
		})
	}
}

func TestClientMetadataDocumentNotThisServer(t *testing.T) {
	meta := newMetadataServer(t)
	e := newEnv(t, envOptions{httpClient: meta.srv.Client(), resource: meta.srv.URL + "/mcp"})
	for _, id := range []string{meta.srv.URL + "/mcp", meta.srv.URL + "/mcp/"} {
		resp, body := e.authorizeClient(id)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "own address") {
			t.Errorf("authorize as %s: status = %d, want 400 naming the reason: %s", id, resp.StatusCode, body)
		}
	}
	if n := meta.count(); n != 0 {
		t.Errorf("fetches = %d, want 0", n)
	}
}

func TestConsentNamesMetadataDocumentHost(t *testing.T) {
	const notice = "Only for an app on this computer"
	meta := newMetadataServer(t)
	host := strings.TrimPrefix(meta.srv.URL, "https://")
	identified := `Identified by <span class="mono">` + host + `</span>`
	e := newEnv(t, envOptions{httpClient: meta.srv.Client()})
	const redirect = "http://127.0.0.1:43210/callback"

	page := e.signIn(authorizeParams(meta.srv.URL+"/loopback.json", redirect, "", newPKCE("cimd")))
	if !strings.Contains(page, identified) || !strings.Contains(page, notice) {
		t.Errorf("consent for a loopback-only metadata document client does not name its host and the loopback notice:\n%s", page)
	}

	meta.set(func(m *metadataServer) {
		m.extra = map[string]any{"redirect_uris": []string{redirect, "https://app.example/cb"}}
	})
	page = e.signIn(authorizeParams(meta.srv.URL+"/web.json", redirect, "", newPKCE("cimd")))
	if !strings.Contains(page, identified) || strings.Contains(page, notice) {
		t.Errorf("consent for a metadata document client with an https redirect: want its host and no loopback notice:\n%s", page)
	}

	page = e.signIn(authorizeParams(e.register(redirect), redirect, "", newPKCE("cimd")))
	if strings.Contains(page, "Identified by") || strings.Contains(page, notice) {
		t.Errorf("consent for a registered client names a host or the loopback notice:\n%s", page)
	}
}
