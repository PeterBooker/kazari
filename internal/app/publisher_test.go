package app_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/publisher/publishertest"
)

func TestCIJobPublishesWithoutAStoredKey(t *testing.T) {
	issuer := publishertest.New(t)
	cfg := testConfig(t)
	in := startWith(t, cfg, app.Options{OIDCClient: issuer.Client()})
	addr := in.app.Addrs().HTTP
	ctx := t.Context()
	admin := apiclient.New("http://admin.localhost", adminToken, apiclient.Options{HTTP: client(addr)})
	member(t, ctx, admin, addr, "ci")

	p, err := admin.AddPublisher(ctx, publisher.AddBody{Issuer: issuer.URL, Repository: "acme/site", Handle: "ci",
		Slugs: []string{"site-pr-*"}, TTL: "30m"})
	if err != nil {
		t.Fatalf("AddPublisher: %v", err)
	}
	listed, err := admin.ListPublishers(ctx)
	if err != nil || len(listed) != 1 || listed[0].ID != p.ID || listed[0].TTL != "30m" {
		t.Fatalf("ListPublishers = %+v, %v; want the one added", listed, err)
	}
	onMain, err := admin.AddPublisher(ctx, publisher.AddBody{Issuer: issuer.URL, Repository: "acme/site", Ref: "refs/heads/main",
		Environment: "production", Handle: "ci", Slugs: []string{"site"}})
	if err != nil || onMain.Ref != "refs/heads/main" || onMain.Environment != "production" {
		t.Fatalf("AddPublisher with conditions = %+v, %v; want them kept", onMain, err)
	}

	job := apiclient.New("http://api.localhost", "", apiclient.Options{HTTP: client(addr)})
	audience := strings.TrimSuffix(cfg.ExternalURL("api"), "/")
	claims := map[string]any{"repository": "acme/site", "repository_id": "4242", "run_id": "77"}
	if _, err := job.CIKey(ctx, issuer.Token(t, in.clock.Now(), "https://api.other.test", claims)); err == nil ||
		!strings.Contains(err.Error(), "unauthorized") {
		t.Errorf("CIKey with a token for another audience: err = %v, want unauthorized", err)
	}
	issued, err := job.CIKey(ctx, issuer.Token(t, in.clock.Now(), audience, claims))
	if err != nil {
		t.Fatalf("CIKey: %v", err)
	}
	if issued.APIKey.Label != "CI acme/site run 77" || issued.APIKey.ExpiresAt == nil {
		t.Errorf("CIKey issued %+v, want a key labelled with the run that expires", issued.APIKey)
	}

	withKey := apiclient.New("http://api.localhost", issued.Key, apiclient.Options{HTTP: client(addr)})
	page := []artifact.FileBody{{Path: "index.html", Content: "preview"}}
	if _, err := withKey.Create(ctx, artifact.CreateBody{Slug: "site-pr-7", Files: page}); err != nil {
		t.Errorf("Create of a slug the publisher names: %v", err)
	}
	if _, err := withKey.Create(ctx, artifact.CreateBody{Slug: "other-page", Files: page}); err == nil ||
		!strings.Contains(err.Error(), "forbidden") {
		t.Errorf("Create of another slug: err = %v, want forbidden", err)
	}

	hc := client(addr)
	post := func(url, token, body string) response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return response{status: resp.StatusCode, header: resp.Header, body: string(raw)}
	}
	fresh := issuer.Token(t, in.clock.Now(), audience, map[string]any{"repository": "acme/site", "repository_id": "4242", "run_id": "78"})
	r := post("http://api.localhost/v1/ci/key", "", `{"token":"`+fresh+`"}`)
	wantStatus(t, r, http.StatusCreated, "POST /v1/ci/key")
	if got := r.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("POST /v1/ci/key: Cache-Control = %q, want no-store for an answer that holds a key", got)
	}
	wantStatus(t, post("http://api.localhost/v1/ci/key", "", `{"token":"not.a.token"}`), http.StatusUnauthorized, "a token that is none")
	wantStatus(t, post("http://api.localhost/v1/ci/key", "", `{}`), http.StatusUnauthorized, "no token")
	wantStatus(t, get(t, hc, "http://api.localhost/v1/ci/key"), http.StatusUnauthorized, "GET /v1/ci/key")
	wantStatus(t, post("http://admin.localhost/v1/publishers", "", `{}`), http.StatusUnauthorized, "POST /v1/publishers without the admin token")
	wantStatus(t, post("http://admin.localhost/v1/publishers", adminToken, `{"issuer":"github","repository":"acme/other","handle":"ci"}`),
		http.StatusUnprocessableEntity, "a publisher without slugs")
	wantStatus(t, post("http://admin.localhost/v1/publishers", adminToken, `{"issuer":"github","repository":"acme/other","handle":"nobody","slugs":["x-*"]}`),
		http.StatusNotFound, "a publisher for an unknown user")
	wantStatus(t, do(t, hc, http.MethodDelete, "http://admin.localhost/v1/publishers/999", adminToken, ""), http.StatusNotFound, "DELETE of an unknown id")
	wantStatus(t, do(t, hc, http.MethodDelete, "http://admin.localhost/v1/publishers/x", adminToken, ""), http.StatusNotFound, "DELETE of no id")

	if err := admin.RemovePublisher(ctx, p.ID); err != nil {
		t.Fatalf("RemovePublisher: %v", err)
	}
	if _, err := job.CIKey(ctx, issuer.Token(t, in.clock.Now(), audience, claims)); err == nil {
		t.Error("CIKey after the publisher was removed gave a key")
	}
	events, err := admin.Audit(ctx, apiclient.AuditParams{Actions: []string{"publisher."}})
	if err != nil || len(events.Events) != 5 {
		t.Errorf("Audit of publisher events = %+v, %v; want the two adds, two keys and the remove", events, err)
	}
}
