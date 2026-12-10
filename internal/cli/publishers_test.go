package cli_test

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

func TestRunAdminPublishers(t *testing.T) {
	used := t0.Add(time.Hour)
	site := publisher.View{ID: 3, Issuer: "https://token.actions.githubusercontent.com", Repository: "acme/site", Handle: "ci",
		Slugs: []string{"site-pr-*", "site"}, Scopes: []string{"artifacts:read", "artifacts:write"}, TTL: "30m", CreatedAt: t0, LastUsedAt: &used}
	onMain := publisher.View{ID: 4, Issuer: "https://token.actions.githubusercontent.com", Repository: "acme/site", Ref: "refs/heads/main",
		Environment: "production", Handle: "ci", Slugs: []string{"site"}, Scopes: []string{"artifacts:read", "artifacts:write"}, TTL: "1h", CreatedAt: t0}
	var body string
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/publishers": replyWith(200, []publisher.View{site, onMain}),
		"POST /v1/publishers": func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			body = strings.TrimSpace(string(b))
			if strings.Contains(body, `"ref"`) {
				reply(w, 201, onMain)
				return
			}
			reply(w, 201, site)
		},
		"DELETE /v1/publishers/3": replyWith(204, nil),
		"DELETE /v1/publishers/9": replyWith(404, wire.ErrorResponse{Error: wire.Error{Code: errcode.NotFound, Message: "publisher not found"}}),
	})
	run := func(args ...string) result {
		return runCLI(t, nil, append([]string{"--admin-url", srv.URL, "--admin-token", "adm", "admin", "publishers"}, args...)...)
	}

	r := run("add", "acme/site", "--user", "ci", "--slugs", "site-pr-*, site", "--ttl", "30m")
	wantBody := `{"issuer":"github","repository":"acme/site","handle":"ci","slugs":["site-pr-*","site"],"ttl":"30m"}`
	wantOut := "publisher 3: jobs of acme/site (https://token.actions.githubusercontent.com) publish site-pr-*, site as ci, with keys that last 30m\n"
	if r.code != 0 || r.stdout != wantOut || body != wantBody {
		t.Errorf("publishers add: exit %d, stdout %q, body %s; want %q and %s", r.code, r.stdout, wantOut, wantBody, body)
	}
	r = run("add", "group/docs", "--user", "ci", "--slugs", "docs", "--issuer", "gitlab", "--scopes", "artifacts:read")
	if wantBody := `{"issuer":"gitlab","repository":"group/docs","handle":"ci","slugs":["docs"],"scopes":["artifacts:read"]}`; r.code != 0 || body != wantBody {
		t.Errorf("publishers add for GitLab: exit %d, body %s; want %s", r.code, body, wantBody)
	}
	r = run("add", "acme/site", "--user", "ci", "--slugs", "site", "--ref", "refs/heads/main", "--environment", "production")
	wantBody = `{"issuer":"github","repository":"acme/site","ref":"refs/heads/main","environment":"production","handle":"ci","slugs":["site"]}`
	wantOut = "publisher 4: jobs of acme/site (https://token.actions.githubusercontent.com) on refs/heads/main in the environment production " +
		"publish site as ci, with keys that last 1h\n"
	if r.code != 0 || r.stdout != wantOut || body != wantBody {
		t.Errorf("publishers add with conditions: exit %d, stdout %q, body %s; want %q and %s", r.code, r.stdout, body, wantOut, wantBody)
	}
	if r = run("add", "acme/site", "--user", "ci"); r.code != exitUsage || !strings.Contains(r.stderr, "--slugs") {
		t.Errorf("publishers add without slugs: exit %d, stderr %q; want a usage error that names --slugs", r.code, r.stderr)
	}

	r = run("list")
	want := "ID  ISSUER                                       REPOSITORY  REF              ENVIRONMENT  USER  SLUGS            SCOPES                           TTL  LAST USED\n" +
		"3   https://token.actions.githubusercontent.com  acme/site   any              any          ci    site-pr-*, site  artifacts:read, artifacts:write  30m  2026-10-01T15:00:00+02:00\n" +
		"4   https://token.actions.githubusercontent.com  acme/site   refs/heads/main  production   ci    site             artifacts:read, artifacts:write  1h   -\n"
	if r.code != 0 || r.stdout != want {
		t.Errorf("publishers list: exit %d, stdout:\n%s\nwant:\n%s", r.code, r.stdout, want)
	}
	if r = run("remove", "3"); r.code != 0 || r.stdout != "removed publisher 3\n" {
		t.Errorf("publishers remove: %+v", r)
	}
	if r = run("remove", "9"); r.code != exitNotFound {
		t.Errorf("publishers remove of an unknown id: exit %d, want %d", r.code, exitNotFound)
	}
}

func TestRunCIKey(t *testing.T) {
	expires := t0.Add(time.Hour)
	issued := user.IssuedKey{Key: "kzk_cijobkey_SECRET", APIKey: user.APIKeyView{Prefix: "cijobkey", Label: "CI acme/site run 77",
		Scopes: []string{"artifacts:read", "artifacts:write"}, Slugs: []string{"site-pr-*"}, ExpiresAt: &expires, CreatedAt: t0}}
	var body, runnerAuth, audience string
	f, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/ci/key": func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			body = strings.TrimSpace(string(b))
			reply(w, 201, issued)
		},
		"GET /runner/idtoken": func(w http.ResponseWriter, r *http.Request) {
			runnerAuth, audience = r.Header.Get("Authorization"), r.URL.Query().Get("audience")
			if r.URL.Query().Get("api-version") != "2.0" {
				t.Errorf("the runner's own query was lost: %s", r.URL.RawQuery)
			}
			reply(w, 200, map[string]string{"value": "github.jwt.token"})
		},
	})
	apiURL := srv.URL + "/v1"

	t.Run("GitHub Actions", func(t *testing.T) {
		r := runCLI(t, map[string]string{
			"KAZARI_URL": apiURL, "GITHUB_ACTIONS": "true",
			"ACTIONS_ID_TOKEN_REQUEST_URL": srv.URL + "/runner/idtoken?api-version=2.0", "ACTIONS_ID_TOKEN_REQUEST_TOKEN": "runner-secret",
		}, "ci-key")
		if r.code != 0 || r.stdout != "kzk_cijobkey_SECRET\n" {
			t.Fatalf("ci-key: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
		}
		if r.stderr != "::add-mask::kzk_cijobkey_SECRET\n" {
			t.Errorf("stderr = %q, want the key masked for the runner", r.stderr)
		}
		if runnerAuth != "Bearer runner-secret" || audience != srv.URL {
			t.Errorf("the runner was asked with Authorization %q for the audience %q, want the runner's token and %q", runnerAuth, audience, srv.URL)
		}
		if body != `{"token":"github.jwt.token"}` {
			t.Errorf("the exchange sent %s", body)
		}
		if last := f.auth[len(f.auth)-1]; last != "" {
			t.Errorf("the exchange sent Authorization %q, want none", last)
		}
	})

	t.Run("a token in the environment", func(t *testing.T) {
		r := runCLI(t, map[string]string{"KAZARI_URL": apiURL, "CI_JOB_JWT": "gitlab.jwt.token"}, "ci-key", "--token-env", "CI_JOB_JWT", "--json")
		if r.code != 0 || !strings.Contains(r.stdout, `"key": "kzk_cijobkey_SECRET"`) || r.stderr != "" {
			t.Errorf("ci-key --json: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
		}
		if body != `{"token":"gitlab.jwt.token"}` {
			t.Errorf("the exchange sent %s", body)
		}
	})

	t.Run("no token", func(t *testing.T) {
		r := runCLI(t, map[string]string{"KAZARI_URL": apiURL}, "ci-key")
		if r.code != exitUsage || r.stdout != "" ||
			!strings.Contains(r.stderr, "id-token: write") || !strings.Contains(r.stderr, "KAZARI_ID_TOKEN and aud: "+srv.URL) {
			t.Errorf("ci-key outside a job: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
		}
	})

	t.Run("an address written another way", func(t *testing.T) {
		upper := strings.Replace(apiURL, "http://127.0.0.1", "HTTP://127.0.0.1", 1)
		r := runCLI(t, map[string]string{
			"KAZARI_URL":                   upper,
			"ACTIONS_ID_TOKEN_REQUEST_URL": srv.URL + "/runner/idtoken?api-version=2.0", "ACTIONS_ID_TOKEN_REQUEST_TOKEN": "runner-secret",
		}, "ci-key")
		if r.code != 0 || audience != srv.URL {
			t.Errorf("ci-key: exit %d, audience %q, want %q; stderr %q", r.code, audience, srv.URL, r.stderr)
		}
	})

	t.Run("plain http to another machine", func(t *testing.T) {
		seen := len(f.seen)
		r := runCLI(t, map[string]string{"KAZARI_URL": "http://api.art.example.com", "KAZARI_ID_TOKEN": "some.jwt.token"}, "ci-key")
		if r.code != exitUsage || !strings.Contains(r.stderr, "over plain http") || len(f.seen) != seen {
			t.Errorf("ci-key over plain http: exit %d, stderr %q, %d requests made; want a refusal before any request", r.code, r.stderr, len(f.seen)-seen)
		}
	})

	t.Run("no address", func(t *testing.T) {
		if r := runCLI(t, map[string]string{"KAZARI_ID_TOKEN": "x"}, "ci-key"); r.code != exitUsage || !strings.Contains(r.stderr, "no API URL") {
			t.Errorf("ci-key without a URL: exit %d, stderr %q", r.code, r.stderr)
		}
	})
}

func TestRunCIKeyOfTwoLines(t *testing.T) {
	for _, key := range []string{"kzk_cijobkey_SECRET\n::add-mask::e", "kzk_cijobkey_SECRET\r::add-mask::e"} {
		_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
			"POST /v1/ci/key": replyWith(201, user.IssuedKey{Key: key}),
		})
		r := runCLI(t, map[string]string{"KAZARI_URL": srv.URL + "/v1", "KAZARI_ID_TOKEN": "some.jwt.token", "GITHUB_ACTIONS": "true"}, "ci-key")
		if r.code != exitError || r.stdout != "" || strings.Contains(r.stderr, "::") {
			t.Errorf("ci-key answered the key %q: exit %d, stdout %q, stderr %q; want an error and no line for the runner", key, r.code, r.stdout, r.stderr)
		}
	}
}

func TestRunCIKeyRefused(t *testing.T) {
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/ci/key": replyWith(401, wire.ErrorResponse{Error: wire.Error{Code: errcode.Unauthorized,
			Message: "publisher: the token was refused: no publisher names the repository acme/site"}}),
	})
	r := runCLI(t, map[string]string{"KAZARI_URL": srv.URL + "/v1", "KAZARI_ID_TOKEN": "some.jwt.token"}, "ci-key")
	if r.code != exitUnauthorized || r.stdout != "" || !strings.Contains(r.stderr, "no publisher names the repository acme/site") {
		t.Errorf("ci-key that is refused: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
}
