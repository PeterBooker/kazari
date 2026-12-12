package app_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/config"
)

// A backup carries the configuration file the server started with, for a new
// host, and the secret written in it stays behind.
func TestBackupCarriesConfiguration(t *testing.T) {
	cfg := testConfig(t)
	path := filepath.Join(t.TempDir(), "kazari.yaml")
	file := "base_domain: localhost\nauth:\n  admin_token: " + adminToken + "\n  oidc:\n    token_key: ${OIDC_KEY}\n"
	if err := os.WriteFile(path, []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	origin := config.Origin{File: path, Keys: map[string]config.Source{"listen.http": {Env: "KAZARI_LISTEN_HTTP"}}}
	in := startWith(t, cfg, app.Options{Origin: origin})
	// The file changes after the start: the backup keeps what the server runs with.
	if err := os.WriteFile(path, []byte("base_domain: elsewhere.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	local := apiclient.New("http://kazari", "", apiclient.Options{HTTP: socketClient(in.app.Addrs().Socket)})
	body, err := local.Backup(context.Background(), false, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "backup")
	err = backup.Extract(body, dir)
	body.Close()
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "config", "kazari.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), adminToken) || !strings.Contains(string(got), "${OIDC_KEY}") || strings.Contains(string(got), "elsewhere") {
		t.Errorf("config/kazari.yaml in the backup = %q, want the file at the start without its admin token", got)
	}
	list, err := os.ReadFile(filepath.Join(dir, "config", "variables"))
	if err != nil {
		t.Fatal(err)
	}
	names, err := backup.ParseVariables(list)
	if diff := cmp.Diff([]string{"KAZARI_AUTH_ADMIN_TOKEN", "KAZARI_LISTEN_HTTP", "OIDC_KEY"}, names); diff != "" || err != nil {
		t.Errorf("config/variables in the backup, %v (-want +got):\n%s", err, diff)
	}
}
