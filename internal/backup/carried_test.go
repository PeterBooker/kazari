package backup_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/backup"
)

const configFile = "base_domain: art.kazari.test\ntls:\n  dns:\n    api_token: ${KAZARI_TLS_DNS_API_TOKEN}\n"

var (
	variables = []string{"KAZARI_AUTH_OIDC_TOKEN_KEY", "KAZARI_TLS_DNS_API_TOKEN"}
	defaults  = []string{"LISTEN_HTTPS"}
)

// The configuration travels with a backup and stays out of the data directory it is restored into.
func TestBackupCarriesConfig(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "one", map[string]string{"index.html": "<h1>one</h1>"})
	s := in.service(backup.Options{ConfigFile: []byte(configFile), Variables: variables, Defaults: defaults})
	var archive bytes.Buffer
	if _, err := s.Write(t.Context(), &archive, backup.WriteOptions{}); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(t.TempDir(), "backup")
	if err := backup.Extract(bytes.NewReader(archive.Bytes()), dir); err != nil {
		t.Fatal(err)
	}
	tree := readTree(t, dir)
	if tree["config/kazari.yaml"] != configFile {
		t.Errorf("config/kazari.yaml of the backup = %q, want %q", tree["config/kazari.yaml"], configFile)
	}
	if got, gotDefaults, err := backup.ParseVariables([]byte(tree["config/variables"])); err != nil || !cmp.Equal(got, variables) || !cmp.Equal(gotDefaults, defaults) {
		t.Errorf("config/variables of the backup = %q, defaults %q, %v; want %q, %q", got, gotDefaults, err, variables, defaults)
	}

	want := backup.Carried{Config: true, Variables: variables, Defaults: defaults}
	for name, restore := range map[string]func(data string) (backup.RestoreSummary, error){
		"directory": func(data string) (backup.RestoreSummary, error) {
			return backup.Restore(dir, data, backup.RestoreOptions{})
		},
		"archive": func(data string) (backup.RestoreSummary, error) {
			return backup.RestoreArchive(t.Context(), bytes.NewReader(archive.Bytes()), data, backup.RestoreOptions{})
		},
	} {
		data := filepath.Join(t.TempDir(), "data")
		sum, err := restore(data)
		if err != nil {
			t.Fatalf("restore of a %s: %v", name, err)
		}
		if diff := cmp.Diff(want, sum.Carried); diff != "" {
			t.Errorf("restore of a %s: carried (-want +got):\n%s", name, diff)
		}
		if _, err := os.Stat(filepath.Join(data, "config")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("restore of a %s put config/ in the data directory: %v", name, err)
		}
	}
}

func TestUpdateDropsWhatIsNoLongerCarried(t *testing.T) {
	in := newInstance(t)
	dir := filepath.Join(t.TempDir(), "backup")
	first, _ := write(t, in.service(backup.Options{ConfigFile: []byte(configFile), Variables: variables}), dir)
	if _, err := backup.Update(bytes.NewReader(first), dir); err != nil {
		t.Fatal(err)
	}
	if tree := readTree(t, dir); tree["config/kazari.yaml"] != configFile || tree["config/variables"] == "" {
		t.Fatalf("the first backup holds %q, want config/kazari.yaml and config/variables", tree)
	}

	// The server now runs from the environment alone.
	archive, _ := write(t, in.service(backup.Options{Variables: variables[:1]}), dir)
	if _, err := backup.Update(bytes.NewReader(archive), dir); err != nil {
		t.Fatalf("Update: %v", err)
	}
	tree := readTree(t, dir)
	if _, ok := tree["config/kazari.yaml"]; ok {
		t.Error("Update from a server without a configuration file kept the earlier config/kazari.yaml")
	}
	if got, _, err := backup.ParseVariables([]byte(tree["config/variables"])); err != nil || !cmp.Equal(got, variables[:1]) {
		t.Errorf("config/variables after the update = %q, %v; want %q", got, err, variables[:1])
	}
}

// A list that is no list costs the report of the variables, not the restore; a check of the backup reports it.
func TestRestoreArchiveSkipsBadVariables(t *testing.T) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range []struct{ name, body string }{{"kazari.db", "SQLite format 3\x00"}, {"config/variables", "KAZARI_X\n\x1b[31mred\n"}} {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: e.name, Size: int64(len(e.body)), Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	archive := b.Bytes()
	sum, err := backup.RestoreArchive(t.Context(), bytes.NewReader(archive), t.TempDir(), backup.RestoreOptions{})
	if err != nil || sum.Carried.Variables != nil {
		t.Errorf("RestoreArchive with a bad list of variables = %+v, %v; want the restore without the list", sum, err)
	}
	opts := backup.VerifyOptions{Referenced: artifact.ReferencedBlobs, TempDir: t.TempDir()}
	if _, err := backup.VerifyArchive(t.Context(), bytes.NewReader(archive), opts); !errors.Is(err, backup.ErrVariables) {
		t.Errorf("VerifyArchive with a bad list of variables = %v, want ErrVariables", err)
	}
}

func TestParseVariables(t *testing.T) {
	tests := []struct {
		name         string
		in           string
		want         []string
		wantDefaults []string
		err          error
	}{
		{"formatted", string(backup.FormatVariables([]string{"A", "B_2"}, []string{"C"})), []string{"A", "B_2"}, []string{"C"}, nil},
		{"unsorted with repeats and blanks", "B\n\n  A  \nB\n# note\n", []string{"A", "B"}, nil, nil},
		{"set and defaulted", "A default\nA\nB  default\n", []string{"A"}, []string{"B"}, nil},
		{"empty", "", nil, nil, nil},
		{"a value", "TOKEN=s3cret\n", nil, nil, backup.ErrVariables},
		{"a default's value", "TOKEN default s3cret\n", nil, nil, backup.ErrVariables},
		{"a leading digit", "1A\n", nil, nil, backup.ErrVariables},
		{"control characters", "A\x1b]0;x\x07\n", nil, nil, backup.ErrVariables},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, gotDefaults, err := backup.ParseVariables([]byte(tt.in))
			if !errors.Is(err, tt.err) || !cmp.Equal(got, tt.want) || !cmp.Equal(gotDefaults, tt.wantDefaults) {
				t.Errorf("ParseVariables(%q) = %q, %q, %v; want %q, %q, %v", tt.in, got, gotDefaults, err, tt.want, tt.wantDefaults, tt.err)
			}
		})
	}
}
