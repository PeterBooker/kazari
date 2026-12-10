package cli_test

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/cli"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/preflight"
	"github.com/PeterBooker/kazari/internal/update"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

const (
	inviteURL = "https://art.test/account/invite?token=kzl_invitetoken"
	resetURL  = "https://art.test/account/reset?token=kzl_resettoken"
	setupURL  = "https://art.test/account/setup?token=kzl_setuptoken"
)

func TestRunAdminAccounts(t *testing.T) {
	expires := t0.Add(7 * 24 * time.Hour)
	active := t0.Add(time.Hour)
	three := 3
	var body, query string
	record := func(status int, v any) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			body, query = strings.TrimSpace(string(b)), r.URL.RawQuery
			reply(w, status, v)
		}
	}
	invite := user.LinkView{ID: 7, User: "carol", Purpose: "invite", CreatedBy: "ann", CreatedAt: t0, ExpiresAt: expires}
	reset := user.LinkView{ID: 8, User: "bob", Purpose: "reset", RevokeAll: true, CreatedBy: "admin", CreatedAt: t0, ExpiresAt: t0.Add(24 * time.Hour)}
	f, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/users": record(200, []user.View{
			{Handle: "ann", Role: "admin", Password: true, Keys: 2, LastActiveAt: &active, CreatedAt: t0},
			{Handle: "bob", Role: "member", DisabledAt: &active, Invited: true, CreatedAt: t0},
			{Handle: "carol", Role: "member", Invited: true, CreatedAt: t0},
			{Handle: "dave", Role: "member", IdentityRefusedAt: &active, CreatedAt: t0},
		}),
		"GET /v1/users/dave": record(200, user.View{Handle: "dave", Role: "member", IdentityRefusedAt: &active, CreatedAt: t0}),
		"GET /v1/users/ann": record(200, user.View{Handle: "ann", Role: "admin", Password: true, Keys: 2, LastActiveAt: &active,
			Sessions: &three, CreatedAt: t0}),
		"GET /v1/users/carol": record(200, user.View{Handle: "carol", DisplayName: "Carol C", Role: "member", Invited: true, CreatedAt: t0}),
		"POST /v1/invites": record(201, user.Invited{User: user.View{Handle: "carol", Role: "member", Invited: true, CreatedAt: t0},
			Link: user.CreatedLink{LinkView: invite, URL: inviteURL}}),
		"POST /v1/users/carol/links":    record(201, user.CreatedLink{LinkView: invite, URL: inviteURL}),
		"POST /v1/users/bob/links":      record(201, user.CreatedLink{LinkView: reset, URL: resetURL}),
		"DELETE /v1/users/bob/sessions": record(204, nil),
		"GET /v1/invites":               record(200, []user.LinkView{reset, invite, {ID: 9, Purpose: "setup", CreatedBy: "admin", CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}}),
		"DELETE /v1/invites/7":          record(204, nil),
		"POST /v1/setup-link": record(201, user.CreatedLink{URL: setupURL,
			ID: 9, Purpose: "setup", CreatedBy: "admin", CreatedAt: t0, ExpiresAt: t0.Add(time.Hour)}),
	})
	tests := []struct {
		args       []string
		wantOut    string
		wantStderr string
		wantBody   string
		wantQuery  string
	}{
		{args: []string{"users", "list"}, wantQuery: "limit=1000", wantOut: "HANDLE  EMAIL  ROLE    STATE     USED  QUOTA  LAST ACTIVE                CREATED\n" +
			"ann     -      admin   active    0 B   -      2026-10-01T15:00:00+02:00  2026-10-01T14:00:00+02:00\n" +
			"bob     -      member  disabled  0 B   -      -                          2026-10-01T14:00:00+02:00\n" +
			"carol   -      member  invited   0 B   -      -                          2026-10-01T14:00:00+02:00\n" +
			"dave    -      member  refused   0 B   -      -                          2026-10-01T14:00:00+02:00\n"},
		{args: []string{"users", "show", "dave"}, wantOut: "handle:            dave\nemail:             -\nrole:              member\n" +
			"storage:           0 B used (no quota)\nidentity refused:  2026-10-01T15:00:00+02:00, until they sign in again\n" +
			"created:           2026-10-01T14:00:00+02:00\n"},
		{args: []string{"users", "show", "ann"}, wantOut: "handle:       ann\nemail:        -\nrole:         admin\nstorage:      0 B used (no quota)\n" +
			"password:     set\nkeys:         2\nlast active:  2026-10-01T15:00:00+02:00\nsessions:     3\ncreated:      2026-10-01T14:00:00+02:00\n"},
		{args: []string{"users", "show", "carol"}, wantOut: "handle:    carol\nname:      Carol C\nemail:     -\nrole:      member\nstorage:   0 B used (no quota)\n" +
			"password:  not set, invited\ncreated:   2026-10-01T14:00:00+02:00\n"},
		{args: []string{"users", "invite", "carol", "--email", "carol@x.test", "--name", "Carol C", "--role", "member", "--quota", "1GiB"},
			wantOut:    inviteURL + "\n",
			wantStderr: "invited carol as member: it works once, until 2026-10-08T14:00:00+02:00; send it over a channel you trust\n",
			wantBody:   `{"handle":"carol","email":"carol@x.test","display_name":"Carol C","role":"member","quota_bytes":1073741824}`},
		{args: []string{"users", "invite", "carol", "--replace"},
			wantOut:    inviteURL + "\n",
			wantStderr: "new invite link for carol: it works once, until 2026-10-08T14:00:00+02:00; send it over a channel you trust\n",
			wantBody:   `{"purpose":"invite"}`},
		{args: []string{"users", "reset-password", "bob", "--revoke-all"},
			wantOut: resetURL + "\n",
			wantStderr: "password reset link for bob, which also revokes their keys and connected apps: " +
				"it works once, until 2026-10-02T14:00:00+02:00; send it over a channel you trust\n",
			wantBody: `{"purpose":"reset","revoke_all":true}`},
		{args: []string{"users", "sign-out", "bob"}, wantOut: "signed bob out of every browser\n"},
		{args: []string{"invites", "list"}, wantOut: "ID  USER   PURPOSE                        BY     CREATED                    EXPIRES\n" +
			"8   bob    reset (revokes keys and apps)  admin  2026-10-01T14:00:00+02:00  2026-10-02T14:00:00+02:00\n" +
			"7   carol  invite                         ann    2026-10-01T14:00:00+02:00  2026-10-08T14:00:00+02:00\n" +
			"9   -      setup                          admin  2026-10-01T14:00:00+02:00  2026-10-01T15:00:00+02:00\n"},
		{args: []string{"invites", "revoke", "7"}, wantOut: "revoked link 7\n"},
		{args: []string{"setup-link"}, wantOut: setupURL + "\n",
			wantStderr: "setup link: whoever opens it becomes the first admin: it works once, until 2026-10-01T15:00:00+02:00; send it over a channel you trust\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			body, query = "", ""
			r := runCLI(t, nil, append([]string{"--admin-url", srv.URL, "--admin-token", "adm", "admin"}, tt.args...)...)
			if r.code != 0 {
				t.Fatalf("%+v", r)
			}
			if diff := cmp.Diff(tt.wantOut, r.stdout); diff != "" {
				t.Errorf("stdout (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff(tt.wantStderr, r.stderr); diff != "" {
				t.Errorf("stderr (-want +got):\n%s", diff)
			}
			if body != tt.wantBody {
				t.Errorf("body = %s, want %s", body, tt.wantBody)
			}
			if query != tt.wantQuery {
				t.Errorf("query = %q, want %q", query, tt.wantQuery)
			}
		})
	}
	for _, a := range f.auth {
		if a != "Bearer adm" {
			t.Errorf("Authorization = %q", a)
		}
	}

	r := runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "--json", "admin", "users", "invite", "carol")
	if r.code != 0 || r.stderr != "" || !strings.Contains(r.stdout, `"url": "`+inviteURL+`"`) || !strings.Contains(r.stdout, `"handle": "carol"`) {
		t.Errorf("invite --json: %+v", r)
	}
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "--json", "admin", "setup-link")
	if r.code != 0 || r.stderr != "" || !strings.Contains(r.stdout, `"url": "`+setupURL+`"`) {
		t.Errorf("setup-link --json: %+v", r)
	}

	seen := len(f.seen)
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "users", "invite", "carol", "--replace", "--role", "admin")
	if r.code != exitUsage || !strings.Contains(r.stderr, "--replace makes a link for an existing user") || len(f.seen) != seen {
		t.Errorf("--replace with --role: %+v, %d requests", r, len(f.seen)-seen)
	}
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "users", "invite", "carol", "--quota", "lots")
	if r.code != exitUsage || !strings.Contains(r.stderr, "--quota") || len(f.seen) != seen {
		t.Errorf("invite with a bad quota: %+v", r)
	}
}

func TestRunAdminLinkErrors(t *testing.T) {
	refuse := func(status int, code, msg string) http.HandlerFunc {
		return replyWith(status, wire.ErrorResponse{Error: wire.Error{Code: code, Message: msg}})
	}
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/setup-link":           refuse(409, errcode.SetupDone, "the instance already has users; an admin invites the others"),
		"POST /v1/invites":              refuse(403, errcode.Forbidden, "built-in accounts are off on this instance"),
		"DELETE /v1/invites/7":          refuse(404, errcode.NotFound, "link not found, or it was used, replaced or has expired"),
		"POST /v1/users/bob/links":      refuse(404, errcode.NotFound, "user not found"),
		"DELETE /v1/users/bob/sessions": refuse(404, errcode.NotFound, "user not found"),
	})
	for _, tt := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"setup-link"}, exitError, "kazari: setup_done: the instance already has users"},
		{[]string{"users", "invite", "carol"}, exitUnauthorized, "kazari: forbidden: built-in accounts are off"},
		{[]string{"invites", "revoke", "7"}, exitNotFound, "kazari: not_found: link not found"},
		{[]string{"users", "reset-password", "bob"}, exitNotFound, "kazari: not_found: user not found"},
		{[]string{"users", "sign-out", "bob"}, exitNotFound, "kazari: not_found: user not found"},
	} {
		r := runCLI(t, nil, append([]string{"--admin-url", srv.URL, "--admin-token", "adm", "admin"}, tt.args...)...)
		if r.code != tt.code || r.stdout != "" || !strings.Contains(r.stderr, tt.want) {
			t.Errorf("%v: %+v, want exit %d and %q", tt.args, r, tt.code, tt.want)
		}
	}
}

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b strings.Builder
	tw := tar.NewWriter(&b)
	// The database first, as the server writes it.
	names := []string{"kazari.db"}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if name != "kazari.db" {
			names = append(names, name)
		}
	}
	for _, name := range names {
		body, ok := files[name]
		if !ok {
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return []byte(b.String())
}

func backupRoute(t *testing.T, query *string) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		*query = r.URL.RawQuery
		files := map[string]string{"kazari.db": "the database", "blobs/ab/abcdef": "a blob"}
		if r.URL.Query().Get("certs") == "true" {
			files["certmagic/key.pem"] = "the private key"
		}
		w.Header().Set("Content-Type", "application/x-tar")
		w.Write(archive(t, files))
	}
}

func TestRunAdminBackup(t *testing.T) {
	var query string
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{"POST /v1/backup": backupRoute(t, &query)})
	dir := filepath.Join(t.TempDir(), "backup")

	r := runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", dir)
	if r.code != 0 || r.stdout != "wrote 2 files, 18 B, to "+dir+"\n" {
		t.Fatalf("%+v", r)
	}
	if query != "" || !strings.Contains(r.stderr, "certmagic/ is not included") {
		t.Errorf("query = %q, stderr = %q", query, r.stderr)
	}
	for name, want := range map[string]string{"kazari.db": "the database", "blobs/ab/abcdef": "a blob"} {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}

	// The server is not asked: a backup it started would be thrown away.
	query = "not asked"
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", dir)
	if r.code != exitUsage || !strings.Contains(r.stderr, "is not empty") || r.stdout != "" || query != "not asked" {
		t.Errorf("into a full directory: %+v, query %q", r, query)
	}
	file := filepath.Join(dir, "kazari.db")
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", file)
	if r.code != exitUsage || !strings.Contains(r.stderr, "is a file") || query != "not asked" {
		t.Errorf("onto a file: %+v, query %q", r, query)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != "the database" {
		t.Errorf("the file the command was pointed at = %q, %v", got, err)
	}

	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "--json", "admin", "backup", filepath.Join(t.TempDir(), "b"))
	if r.code != 0 || !strings.Contains(r.stdout, `"files": 2`) || !strings.Contains(r.stdout, `"bytes": 18`) || !strings.Contains(r.stdout, `"certificates": false`) {
		t.Errorf("--json: %+v", r)
	}
}

func TestRunAdminBackupUpdate(t *testing.T) {
	held, gone := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	added := strings.Repeat("ef", 32)
	var sent string
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{"POST /v1/backup": func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		sent = string(b)
		w.Header().Set("Content-Type", "application/x-tar")
		w.Write(archive(t, map[string]string{"kazari.db": "the database, later", "blobs/ef/" + added: "a new blob", "gone": gone + "\n"}))
	}})
	dir := filepath.Join(t.TempDir(), "backup")
	for name, body := range map[string]string{"kazari.db": "the database", "blobs/ab/" + held: "a blob", "blobs/cd/" + gone: "a blob of a deleted page"} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	r := runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", "--update", dir)
	if want := "wrote 2 files, 29 B, and removed 1; " + dir + " holds 3 files, 35 B\n"; r.code != 0 || r.stdout != want {
		t.Fatalf("%+v, want stdout %q", r, want)
	}
	if want := held + "\n" + gone + "\n"; sent != want {
		t.Errorf("the command sent %q as the blobs it holds, want %q", sent, want)
	}
	for name, want := range map[string]string{"kazari.db": "the database, later", "blobs/ab/" + held: "a blob", "blobs/ef/" + added: "a new blob"} {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "blobs", "cd", gone)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the blob the server no longer has: %v, want it removed", err)
	}

	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "--json", "admin", "backup", "--update", dir)
	for _, want := range []string{`"files": 3`, `"written_files": 2`, `"written_bytes": 29`, `"removed_files": 0`} {
		if r.code != 0 || !strings.Contains(r.stdout, want) {
			t.Errorf("--json: %+v, want %s", r, want)
		}
	}

	// Not a backup: the server is not asked and nothing is written beside the files.
	sent = "not asked"
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", "--update", other)
	if r.code != exitUsage || !strings.Contains(r.stderr, "holds no kazari.db") || sent != "not asked" {
		t.Errorf("--update of a directory that is no backup: %+v, sent %q", r, sent)
	}

	// A directory that does not exist yet gets a whole backup.
	fresh := filepath.Join(t.TempDir(), "fresh")
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", "--update", fresh)
	if r.code != 0 || sent != "" || !strings.HasPrefix(r.stdout, "wrote 2 files") {
		t.Errorf("--update of a directory that does not exist: %+v, sent %q", r, sent)
	}
}

func TestRunAdminBackupOverSocket(t *testing.T) {
	var (
		query   string
		proxied atomic.Bool // the server has no certmagic/ to send
	)
	withCerts := backupRoute(t, &query)
	f := &fakeAPI{t: t, routes: map[string]http.HandlerFunc{"POST /v1/backup": func(w http.ResponseWriter, r *http.Request) {
		if !proxied.Load() {
			withCerts(w, r)
			return
		}
		query = r.URL.RawQuery
		w.Write(archive(t, map[string]string{"kazari.db": "the database"}))
	}}}
	socket := serveSocket(t, f)

	dir := filepath.Join(t.TempDir(), "backup")
	r := runCLI(t, nil, "--admin-socket", socket, "admin", "backup", dir)
	if r.code != 0 || r.stderr != "" || r.stdout != "wrote 3 files, 33 B, to "+dir+"\n" || query != "certs=true" {
		t.Fatalf("%+v, query %q", r, query)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "certmagic", "key.pem")); err != nil || string(got) != "the private key" {
		t.Errorf("certmagic/key.pem = %q, %v", got, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "kazari.db")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("kazari.db mode = %v, %v; want 0600", info.Mode(), err)
	}

	dir = filepath.Join(t.TempDir(), "backup")
	r = runCLI(t, nil, "--admin-socket", socket, "admin", "backup", "--no-certs", dir)
	if r.code != 0 || query != "" || r.stdout != "wrote 2 files, 18 B, to "+dir+"\n" {
		t.Errorf("--no-certs: %+v, query %q", r, query)
	}

	// A server behind a proxy has no certificates to give.
	r = runCLI(t, nil, "--admin-socket", socket, "--json", "admin", "backup", filepath.Join(t.TempDir(), "backup"))
	if r.code != 0 || query != "certs=true" || !strings.Contains(r.stdout, `"certificates": true`) {
		t.Errorf("--json over the socket: %+v, query %q", r, query)
	}
	proxied.Store(true)
	r = runCLI(t, nil, "--admin-socket", socket, "--json", "admin", "backup", filepath.Join(t.TempDir(), "backup"))
	if r.code != 0 || query != "certs=true" || !strings.Contains(r.stdout, `"certificates": false`) {
		t.Errorf("--json over the socket of a server without certificates: %+v, query %q", r, query)
	}
}

func TestRunAdminBackupErrors(t *testing.T) {
	status, code := 409, errcode.BackupRunning
	arrived, cut := "blobs/ab/"+strings.Repeat("ab", 32), "blobs/cd/"+strings.Repeat("cd", 32)
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"POST /v1/backup": func(w http.ResponseWriter, r *http.Request) {
			if status == 200 {
				// Cut short inside the last blob, as a failed server backup is.
				whole := archive(t, map[string]string{"kazari.db": strings.Repeat("x", 4096), arrived: "a blob", cut: strings.Repeat("y", 4096)})
				w.Write(whole[:len(whole)-4096])
				return
			}
			reply(w, status, wire.ErrorResponse{Error: wire.Error{Code: code, Message: "refused"}})
		},
	})
	dir := filepath.Join(t.TempDir(), "backup")
	r := runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", dir)
	if r.code != exitError || !strings.Contains(r.stderr, "kazari: backup_running: refused") {
		t.Errorf("a running backup: %+v", r)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("a refused backup created %s: %v", dir, err)
	}
	status, code = 507, errcode.NoSpace
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", dir)
	if r.code != exitError || !strings.Contains(r.stderr, "kazari: no_space: refused") {
		t.Errorf("no space: %+v", r)
	}
	status = 200
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", dir)
	if r.code != exitError || !strings.Contains(r.stderr, "the backup is incomplete") || r.stdout != "" {
		t.Errorf("a truncated archive: %+v", r)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(arrived))); err != nil {
		t.Errorf("the blob that arrived before the archive was cut: %v", err)
	}
	for _, name := range []string{"kazari.db", cut} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a truncated archive left %s (%v), want no such file", name, err)
		}
	}
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "backup", "--update", dir)
	if r.code != exitUsage || !strings.Contains(r.stderr, "holds no kazari.db") {
		t.Errorf("--update of the directory a truncated archive left: %+v", r)
	}
}

func TestRunAdminReady(t *testing.T) {
	out := preflight.ReportView{Ready: true, CheckedAt: t0, Checks: []preflight.FindingView{
		{Check: "config", Status: "ok", Detail: "valid"},
		{Check: "disk", Status: "warn", Detail: "8% free on /data; free some space"},
	}}
	var query string
	_, srv := newFakeAPI(t, map[string]http.HandlerFunc{
		"GET /v1/ready": func(w http.ResponseWriter, r *http.Request) {
			query = r.URL.RawQuery
			reply(w, 200, out)
		},
	})
	r := runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "ready")
	want := "config       ok    valid\ndisk         warn  8% free on /data; free some space\n\nall checks passed, 1 warning(s)\nchecked 2026-10-01T14:00:00+02:00\n"
	if r.code != 0 || r.stderr != "" || query != "" {
		t.Fatalf("%+v, query %q", r, query)
	}
	if diff := cmp.Diff(want, r.stdout); diff != "" {
		t.Errorf("stdout (-want +got):\n%s", diff)
	}

	out.Ready = false
	out.Checks = append(out.Checks, preflight.FindingView{Check: "dns", Status: "fail", Detail: "*.art.test does not resolve; add the wildcard record"})
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "ready", "--fresh")
	if r.code != exitError || query != "fresh=true" || !strings.Contains(r.stdout, "dns          fail  *.art.test does not resolve; add the wildcard record\n\n1 check(s) failed\n") ||
		r.stderr != "kazari: readiness checks failed\n" {
		t.Errorf("with a failing check: %+v, query %q", r, query)
	}
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "--json", "admin", "ready")
	if r.code != exitError || !strings.Contains(r.stdout, `"ready": false`) || !strings.Contains(r.stdout, `"status": "fail"`) {
		t.Errorf("--json with a failing check: %+v", r)
	}

	// Only a newer release is worth a line.
	out.Ready, out.Checks = true, out.Checks[:1]
	out.Update = &update.ResultView{Latest: "0.7.0", CheckedAt: t0}
	if r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "ready"); r.code != 0 || strings.Contains(r.stdout, "release") {
		t.Errorf("up to date: %+v", r)
	}
	out.Update = &update.ResultView{Latest: "0.8.0", Newer: true, CheckedAt: t0}
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "admin", "ready")
	if r.code != 0 || !strings.HasSuffix(r.stdout, "a newer release is available: 0.8.0 (checked 2026-10-01T14:00:00+02:00)\n") {
		t.Errorf("a newer release: %+v", r)
	}
	r = runCLI(t, nil, "--admin-url", srv.URL, "--admin-token", "adm", "--json", "admin", "ready")
	if r.code != 0 || !strings.Contains(r.stdout, `"latest": "0.8.0"`) || !strings.Contains(r.stdout, `"newer": true`) {
		t.Errorf("--json with a newer release: %+v", r)
	}
}

func serveSocket(t *testing.T, h http.Handler) string {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "kz") //nolint:usetesting // a Unix socket's path is bounded at about a hundred bytes, and t.TempDir's holds the test's name
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	socket := filepath.Join(sockDir, "admin.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket
}

func TestAdminSocketTimeoutAndRetry(t *testing.T) {
	release := make(chan struct{})
	var busy atomic.Int32
	socket := serveSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/jobs" {
			<-release
			return
		}
		if busy.Add(1) == 1 {
			w.Header().Set("Retry-After", "7")
			reply(w, http.StatusServiceUnavailable, wire.ErrorResponse{Error: wire.Error{Code: "unavailable", Message: "busy"}})
			return
		}
		reply(w, 200, wire.Health{Status: "ok", Version: "1.0"})
	}))
	t.Cleanup(func() { close(release) })

	done := make(chan result, 1)
	go func() { done <- runCLI(t, nil, "--timeout", "50ms", "--admin-socket", socket, "admin", "jobs", "list") }()
	select {
	case r := <-done:
		if r.code != exitError || !strings.Contains(r.stderr, "Client.Timeout") {
			t.Errorf("admin jobs list --timeout 50ms on a socket that never answers: %+v", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("admin jobs list --timeout 50ms over the admin socket still waits after 10s")
	}

	var waits []time.Duration
	r := runEnv(t, cli.Env{LookupEnv: envMap(map[string]string{"HOME": t.TempDir()}), Sleep: func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}}, "--admin-socket", socket, "admin", "health")
	if r.code != 0 || !slices.Equal(waits, []time.Duration{7 * time.Second}) {
		t.Errorf("admin health over a busy socket: %+v, waits %v; want one wait of 7s", r, waits)
	}
}
