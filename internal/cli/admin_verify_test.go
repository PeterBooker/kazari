package cli_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/cli"
)

func TestAdminVerifyBackup(t *testing.T) {
	_, env, addr := startLocal(t)
	if r := runCLI(t, env, "admin", "users", "create", "ana"); r.code != 0 {
		t.Fatalf("admin users create: %+v", r)
	}
	r := runCLI(t, env, "admin", "keys", "issue", "ana")
	if r.code != 0 {
		t.Fatalf("admin keys issue: %+v", r)
	}
	var d net.Dialer
	e := cli.Env{
		LookupEnv: envMap(map[string]string{"HOME": t.TempDir(), "KAZARI_URL": "http://api.kazari.localhost", "KAZARI_TOKEN": strings.TrimSpace(r.stdout)}),
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr)
		}},
	}
	if r := runEnv(t, e, "deploy", writeTree(t, map[string]string{"index.html": "<h1>one</h1>"}), "--slug", "site"); r.code != 0 {
		t.Fatalf("deploy: %+v", r)
	}
	dir := filepath.Join(t.TempDir(), "backup")
	if r := runCLI(t, env, "admin", "backup", dir); r.code != 0 {
		t.Fatalf("admin backup: %+v", r)
	}
	r = runCLI(t, env, "admin", "backup", "-")
	if r.code != 0 {
		t.Fatalf("admin backup -: %+v", r)
	}
	archive := r.stdout
	archivePath := filepath.Join(t.TempDir(), "kazari.tar")
	if err := os.WriteFile(archivePath, []byte(archive), 0o600); err != nil {
		t.Fatal(err)
	}

	for name, r := range map[string]result{
		"directory":         runCLI(t, env, "admin", "verify-backup", dir),
		"archive file":      runCLI(t, env, "admin", "verify-backup", archivePath),
		"standard input":    runCLIWith(t, env, strings.NewReader(archive), func() bool { return false }, "admin", "verify-backup", "-"),
		"directory, --json": runCLI(t, env, "--json", "admin", "verify-backup", dir),
	} {
		if r.code != 0 {
			t.Errorf("verify-backup of a sound %s: %+v", name, r)
			continue
		}
		if strings.HasSuffix(name, "--json") {
			var out struct {
				OK        bool     `json:"ok"`
				Variables []string `json:"variables"`
			}
			if err := json.Unmarshal([]byte(r.stdout), &out); err != nil || !out.OK || len(out.Variables) == 0 {
				t.Errorf("verify-backup --json of a sound %s = %s (%v), want ok and the variables the server read", name, r.stdout, err)
			}
			continue
		}
		// --local reads no file: the backup names the KAZARI_* variables the server read.
		for _, want := range []string{"database  sound\n", "all present and intact", "config    no configuration file, and the names of", "KAZARI_DATA_DIR"} {
			if !strings.Contains(r.stdout, want) {
				t.Errorf("verify-backup of a sound %s printed %q, want %q in it", name, r.stdout, want)
			}
		}
	}

	r = runCLI(t, env, "admin", "restore-backup", archivePath, "--data-dir", filepath.Join(t.TempDir(), "data"))
	if r.code != 0 || !strings.Contains(r.stdout, "the server read these variables, which the backup names but does not hold: ") {
		t.Errorf("restore names the variables the backup names: %+v", r)
	}

	var blob string
	err := filepath.WalkDir(filepath.Join(dir, "blobs"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			blob = p
		}
		return err
	})
	if err != nil || blob == "" {
		t.Fatalf("no blob in the backup: %v", err)
	}
	if err := os.WriteFile(blob, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = runCLI(t, env, "admin", "verify-backup", dir)
	if r.code != 1 || !strings.Contains(r.stdout, "0 missing, 1 damaged") || !strings.Contains(r.stdout, "damaged "+filepath.Base(blob)) ||
		!strings.Contains(r.stderr, "the backup is damaged") {
		t.Errorf("verify-backup of a backup with a blob changed: %+v", r)
	}

	if r := runCLI(t, env, "admin", "verify-backup", filepath.Join(dir, "kazari.db")); r.code != 2 || !strings.Contains(r.stderr, "is a database copy") {
		t.Errorf("verify-backup of a database copy: %+v", r)
	}
	if r := runCLI(t, env, "admin", "verify-backup", t.TempDir()); r.code != 2 || !strings.Contains(r.stderr, "has no kazari.db") {
		t.Errorf("verify-backup of a directory that is no backup: %+v", r)
	}
	if r := runCLI(t, env, "admin", "verify-backup", env["KAZARI_DATA_DIR"]); r.code != 2 || !strings.Contains(r.stderr, "running server") {
		t.Errorf("verify-backup of a running server's data directory: %+v", r)
	}
	r = runCLIWith(t, env, strings.NewReader(""), func() bool { return true }, "admin", "verify-backup", "-")
	if r.code != 2 || !strings.Contains(r.stderr, "standard input is a terminal") {
		t.Errorf("verify-backup from a terminal: %+v", r)
	}
	if r := runCLIWith(t, env, strings.NewReader(archive[:len(archive)/2]), func() bool { return false }, "admin", "verify-backup", "-"); r.code != 1 {
		t.Errorf("verify-backup of an archive cut short: %+v", r)
	}
}

func TestCarriedText(t *testing.T) {
	tests := []struct {
		name string
		in   backup.Carried
		want string
	}{
		{"file and variables", backup.Carried{Config: true, Variables: []string{"A", "B"}},
			"kazari.yaml, and the names of 2 variables it reads: A, B"},
		{"defaults", backup.Carried{Config: true, Variables: []string{"A"}, Defaults: []string{"PORT"}},
			"kazari.yaml, and the names of 1 variables it reads: A; 1 more with a default in the file: PORT"},
		{"defaults alone", backup.Carried{Defaults: []string{"PORT"}},
			"no configuration file, and no variables; 1 more with a default in the file: PORT"},
	}
	for _, tt := range tests {
		if got := cli.CarriedText(tt.in); got != tt.want {
			t.Errorf("carriedText(%+v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
