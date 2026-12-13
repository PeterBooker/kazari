package backup_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/backup"
	"github.com/PeterBooker/kazari/internal/units"
)

// clock is a time the test moves on.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// blobFiles maps each blob under dir/blobs to its path.
func blobFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(filepath.Join(dir, "blobs"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		out[d.Name()] = p
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	fa, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	fb, err := os.Stat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(fa, fb)
}

func listNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestWriteDated(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "first", map[string]string{"index.html": "<h1>first</h1>", "shared.css": "body {}"})
	certs := filepath.Join(in.dir, "certmagic", "acme", "site.key")
	writeTree(t, filepath.Dir(certs), map[string]string{"site.key": "key 1"})
	clk := &clock{start}
	svc := in.service(backup.Options{Now: clk.now})
	dir := filepath.Join(t.TempDir(), "backups")

	first, err := svc.WriteDated(t.Context(), dir)
	if err != nil {
		t.Fatalf("WriteDated into a new directory: %v", err)
	}
	if want := "kazari-art.example.com-20261121-090000"; first.Name != want {
		t.Errorf("WriteDated name = %q, want %q", first.Name, want)
	}
	if first.Linked != 0 || !first.Certificates || first.Files != 4 || first.Bytes != first.Copied {
		t.Errorf("first WriteDated = %+v, want 4 files copied, the certificate among them", first)
	}
	if fi, err := os.Stat(filepath.Join(dir, first.Name, "kazari.db")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("kazari.db = %v, %v; want mode 0600", fi, err)
	}

	in.publish(t, "second", map[string]string{"index.html": "<h1>second</h1>", "shared.css": "body {}"})
	writeTree(t, filepath.Dir(certs), map[string]string{"site.key": "key 2"})
	clk.t = start.Add(24 * time.Hour)
	second, err := svc.WriteDated(t.Context(), dir)
	if err != nil {
		t.Fatalf("WriteDated after the first: %v", err)
	}
	if second.Linked != 2 || second.Files != 5 {
		t.Errorf("second WriteDated = %+v, want 5 files, the 2 blobs of the first linked", second)
	}

	before, after := blobFiles(t, filepath.Join(dir, first.Name)), blobFiles(t, filepath.Join(dir, second.Name))
	if diff := cmp.Diff(blobFiles(t, in.dir), after, cmp.Comparer(func(a, b string) bool { return filepath.Base(a) == filepath.Base(b) })); diff != "" {
		t.Errorf("blobs of the second backup (-live +backup):\n%s", diff)
	}
	for name, p := range before {
		if !sameFile(t, p, after[name]) {
			t.Errorf("blob %s of the second backup is a copy, want a link to the first's", name)
		}
	}
	if got := readTree(t, filepath.Join(dir, second.Name, "certmagic"))["acme/site.key"]; got != "key 2" {
		t.Errorf("certificate in the second backup = %q, want the renewed one", got)
	}
	if got := svc.LastSuccess(); !got.Equal(clk.t) {
		t.Errorf("LastSuccess() = %v, want %v", got, clk.t)
	}

}

func TestWriteDatedWithoutLinks(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "page", map[string]string{"index.html": "hello", "app.css": "body {}"})
	clk := &clock{start}
	svc := in.service(backup.Options{Now: clk.now})
	links := 0
	svc.SetLink(func(string, string) error {
		links++
		return &os.LinkError{Op: "link", Err: errors.New("operation not permitted")}
	})
	dir := t.TempDir()
	first, err := svc.WriteDated(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	clk.t = start.Add(time.Hour)
	second, err := svc.WriteDated(t.Context(), dir)
	if err != nil {
		t.Fatalf("WriteDated on a filesystem without links: %v", err)
	}
	if second.Linked != 0 || second.Files != 3 || second.Copied != second.Bytes {
		t.Errorf("WriteDated without links = %+v, want every file copied", second)
	}
	if links != 1 {
		t.Errorf("links tried = %d, want 1: the first failure stops the others", links)
	}
	before, after := blobFiles(t, filepath.Join(dir, first.Name)), blobFiles(t, filepath.Join(dir, second.Name))
	for name, p := range before {
		if sameFile(t, p, after[name]) {
			t.Errorf("blob %s is a link after the link failed", name)
		}
	}
}

// A blob damaged on the backup disk is copied afresh from the data directory, not
// linked into the next backup, which then verifies.
func TestWriteDatedCopiesDamagedBlob(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "page", map[string]string{"index.html": "<h1>page</h1>", "app.css": "body {}"})
	clk := &clock{start}
	svc := in.service(backup.Options{Now: clk.now})
	dir := t.TempDir()
	first, err := svc.WriteDated(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	damaged := blobPath(filepath.Join(dir, first.Name), "body {}")
	if err := os.WriteFile(damaged, []byte("body {{"), 0o600); err != nil {
		t.Fatal(err)
	}

	clk.t = start.Add(24 * time.Hour)
	second, err := svc.WriteDated(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{hashOf("body {}")}; second.Linked != 1 || !cmp.Equal(want, second.Damaged) {
		t.Errorf("WriteDated after a blob was damaged = %+v, want 1 linked and %v damaged", second, want)
	}
	v, err := backup.Verify(t.Context(), filepath.Join(dir, second.Name), verifyOptions(t))
	if err != nil || !v.OK() {
		t.Errorf("Verify of the backup after a damaged one = %+v, %v; want it sound", v, err)
	}
}

// slowDB checks what the backup directory holds while the database is copied, or fails the copy.
type slowDB struct {
	backup.Database
	during func(path string)
	err    error
}

func (s slowDB) VacuumInto(ctx context.Context, path string) error {
	if s.during != nil {
		s.during(path)
	}
	if s.err != nil {
		return s.err
	}
	return s.Database.VacuumInto(ctx, path)
}

func TestWriteDatedUnderDotName(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "page", map[string]string{"index.html": "hello"})
	dir := t.TempDir()
	// What a run stopped by a crash left, and what is not this instance's.
	writeTree(t, dir, map[string]string{
		".kazari-art.example.com-20261120-090000.part/kazari.db":   "half",
		".kazari-other.example.com-20261121-085900.part/kazari.db": "another instance's, running",
		"notes.txt":              "mine",
		".kazari-mine.part/keep": "mine",
	})

	var during []string
	opts := backup.Options{
		DBPath: filepath.Join(in.dir, "kazari.db"), BlobDir: filepath.Join(in.dir, "blobs"),
		Now: func() time.Time { return start }, Instance: "art.example.com",
	}
	svc := backup.New(slowDB{Database: in.db, during: func(path string) {
		during = listNames(t, dir)
		if base := filepath.Base(filepath.Dir(path)); base != ".kazari-art.example.com-20261121-090000.part" {
			t.Errorf("database copied into %s, want the dot directory", base)
		}
	}}, opts)
	sum, err := svc.WriteDated(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".kazari-art.example.com-20261121-090000.part", ".kazari-mine.part", ".kazari-other.example.com-20261121-085900.part", "notes.txt"}; !cmp.Equal(want, during) {
		t.Errorf("backup directory while writing = %v, want %v", during, want)
	}
	if want := []string{".kazari-mine.part", ".kazari-other.example.com-20261121-085900.part", sum.Name, "notes.txt"}; !cmp.Equal(want, listNames(t, dir)) {
		t.Errorf("backup directory after = %v, want %v", listNames(t, dir), want)
	}
}

// damagingDB damages the database copy it writes, as a failing disk under data_dir would.
type damagingDB struct{ backup.Database }

func (d damagingDB) VacuumInto(ctx context.Context, path string) error {
	if err := d.Database.VacuumInto(ctx, path); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	// Past the first page, which says how the file is laid out, into the tables.
	_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, 4096), 4096)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func TestWriteDatedChecksTheDatabase(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "page", map[string]string{"index.html": "hello"})
	dir := t.TempDir()
	opts := backup.Options{DBPath: filepath.Join(in.dir, "kazari.db"), BlobDir: filepath.Join(in.dir, "blobs"), Now: func() time.Time { return start }}
	if _, err := backup.New(damagingDB{in.db}, opts).WriteDated(t.Context(), dir); err == nil {
		t.Error("WriteDated of a damaged database copy succeeded, want an error")
	}
	if names := listNames(t, dir); len(names) != 0 {
		t.Errorf("backup directory after a damaged copy = %v, want it empty", names)
	}
}

func TestWriteDatedFails(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "page", map[string]string{"index.html": "hello"})
	dir := t.TempDir()
	clk := &clock{start}
	opts := backup.Options{DBPath: filepath.Join(in.dir, "kazari.db"), BlobDir: filepath.Join(in.dir, "blobs"), Now: clk.now}
	if _, err := backup.New(in.db, opts).WriteDated(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	earlier := readTree(t, dir)

	clk.t = start.Add(24 * time.Hour)
	failing := backup.New(slowDB{Database: in.db, err: errors.New("disk I/O error")}, opts)
	if _, err := failing.WriteDated(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "disk I/O error") {
		t.Errorf("WriteDated with a failing copy = %v, want the copy's error", err)
	}
	if diff := cmp.Diff(earlier, readTree(t, dir)); diff != "" {
		t.Errorf("backup directory after a failed backup (-before +after):\n%s", diff)
	}
	if got := failing.LastSuccess(); !got.IsZero() {
		t.Errorf("LastSuccess() after a failed backup = %v, want zero", got)
	}

	full := backup.New(in.db, backup.Options{DBPath: opts.DBPath, BlobDir: opts.BlobDir, Now: clk.now,
		Free: func(string) (uint64, error) { return 0, nil }})
	if _, err := full.WriteDated(t.Context(), dir); !errors.Is(err, backup.ErrNoSpace) {
		t.Errorf("WriteDated into a full disk = %v, want ErrNoSpace", err)
	}
	if diff := cmp.Diff(earlier, readTree(t, dir)); diff != "" {
		t.Errorf("backup directory after a refused backup (-before +after):\n%s", diff)
	}
}

func TestPruneDated(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"kazari-art.example.com-20261119-090000/kazari.db":   "1",
		"kazari-art.example.com-20261120-090000/kazari.db":   "2",
		"kazari-art.example.com-20261121-090000/kazari.db":   "3",
		"kazari-art.example.com-20261118-090000.tar":         "an archive",
		"kazari-latest/kazari.db":                            "an --update directory",
		"kazari-art.example.com-20261117-9/kazari.db":        "not a dated name",
		"kazari-other.example.com-20261101-090000/kazari.db": "another instance's",
	})
	now := start
	n, err := backup.PruneDated(dir, "art.example.com", 2, now, "kazari-art.example.com-20261121-090000")
	if err != nil || n != 1 {
		t.Errorf("PruneDated(keep 2) = %d, %v; want 1 removed", n, err)
	}
	want := []string{
		"kazari-art.example.com-20261117-9", "kazari-art.example.com-20261118-090000.tar", "kazari-art.example.com-20261120-090000",
		"kazari-art.example.com-20261121-090000", "kazari-latest", "kazari-other.example.com-20261101-090000",
	}
	if diff := cmp.Diff(want, listNames(t, dir)); diff != "" {
		t.Errorf("after PruneDated (-want +got):\n%s", diff)
	}
	if n, err := backup.PruneDated(dir, "art.example.com", 2, now, "kazari-art.example.com-20261121-090000"); err != nil || n != 0 {
		t.Errorf("PruneDated again = %d, %v; want 0", n, err)
	}
}

// A backup named while the clock ran ahead would outrank every one taken since:
// retention leaves it alone, and never removes the backup it was run after.
func TestPruneDatedFromTheFuture(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"kazari-art.example.com-20991231-000000/kazari.db": "named ahead of the clock",
		"kazari-art.example.com-20261121-093000/kazari.db": "within the slack",
		"kazari-art.example.com-20261120-090000/kazari.db": "yesterday",
		"kazari-art.example.com-20261121-090000/kazari.db": "just written",
	})
	n, err := backup.PruneDated(dir, "art.example.com", 1, start, "kazari-art.example.com-20261121-090000")
	if err != nil || n != 2 {
		t.Errorf("PruneDated(keep 1) = %d, %v; want 2 removed", n, err)
	}
	want := []string{"kazari-art.example.com-20261121-090000", "kazari-art.example.com-20991231-000000"}
	if diff := cmp.Diff(want, listNames(t, dir)); diff != "" {
		t.Errorf("after PruneDated (-want +got):\n%s", diff)
	}
}

func TestScheduled(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "page", map[string]string{"index.html": "hello"})
	clk := &clock{start}
	log := audit.NewLog(in.db)
	svc := in.service(backup.Options{Now: clk.now, Audit: log})
	dir := filepath.Join(t.TempDir(), "backups")
	cfg := backup.DefaultConfig()
	cfg.Dir, cfg.Keep = dir, 2
	writeTree(t, dir, map[string]string{"kazari-art.example.com-20991231-000000/kazari.db": "named ahead of the clock"})

	for i := range 3 {
		clk.t = start.Add(time.Duration(i) * 24 * time.Hour)
		rep, err := svc.Scheduled(t.Context(), cfg, false)
		if err != nil || rep.Skipped != "" || rep.Written.Name != backup.DatedName("art.example.com", clk.t) {
			t.Fatalf("Scheduled, run %d = %+v, %v; want a backup", i+1, rep, err)
		}
	}
	want := []string{"kazari-art.example.com-20261122-090000", "kazari-art.example.com-20261123-090000", "kazari-art.example.com-20991231-000000"}
	if diff := cmp.Diff(want, listNames(t, dir)); diff != "" {
		t.Errorf("backups kept after three runs (-want +got):\n%s", diff)
	}

	// Soon after the last, as a server restarted within the hour would run it.
	clk.t = clk.t.Add(time.Hour)
	rep, err := svc.Scheduled(t.Context(), cfg, false)
	if err != nil || rep.Skipped == "" || !strings.Contains(rep.Skipped, "kazari-art.example.com-20261123-090000") {
		t.Errorf("Scheduled an hour after the last = %+v, %v; want it skipped", rep, err)
	}
	if diff := cmp.Diff(want, listNames(t, dir)); diff != "" {
		t.Errorf("backups after a run within half the interval (-want +got):\n%s", diff)
	}

	// Asked for, it runs whatever the age of the last.
	rep, err = svc.Scheduled(t.Context(), cfg, true)
	if err != nil || rep.Skipped != "" || rep.Removed != 1 {
		t.Errorf("Scheduled when triggered = %+v, %v; want a backup and the oldest removed", rep, err)
	}
	want = []string{"kazari-art.example.com-20261123-090000", "kazari-art.example.com-20261123-100000", "kazari-art.example.com-20991231-000000"}
	if diff := cmp.Diff(want, listNames(t, dir)); diff != "" {
		t.Errorf("backups after a triggered run (-want +got):\n%s", diff)
	}

	p, err := log.List(t.Context(), audit.Query{Actions: []string{audit.BackupCreate}})
	if err != nil {
		t.Fatalf("list backup.create events: %v", err)
	}
	if len(p.Events) != 4 || p.Events[0].Actor != "scheduler" {
		t.Errorf("backup.create events = %+v, want 4 by the scheduler", p.Events)
	}
}

func TestConfigValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*backup.Config)
		want   string // "" for valid
	}{
		{"default", func(*backup.Config) {}, ""},
		{"scheduled", func(c *backup.Config) { c.Dir = "/backup/kazari" }, ""},
		{"interval ignored without dir", func(c *backup.Config) { c.Interval = units.Duration(time.Minute) }, ""},
		{"relative dir", func(c *backup.Config) { c.Dir = "backups" }, `backup.dir: "backups" is not an absolute path`},
		{"interval too short", func(c *backup.Config) { c.Dir, c.Interval = "/backup", units.Duration(30*time.Minute) }, "backup.interval: 30m is shorter than 1h"},
		{"interval reaches max_age", func(c *backup.Config) { c.Dir, c.Interval = "/backup", c.MaxAge }, "backup.interval: 48h can leave up to"},
		{"interval reaches max_age after a skip", func(c *backup.Config) { c.Dir, c.Interval = "/backup", units.Duration(30*time.Hour) },
			"backup.interval: 30h can leave up to 48h between backups"},
		{"interval with room for a skip", func(c *backup.Config) { c.Dir, c.Interval = "/backup", units.Duration(29*time.Hour) }, ""},
		{"max_age off", func(c *backup.Config) { c.Dir, c.Interval, c.MaxAge = "/backup", units.Duration(72*time.Hour), 0 }, ""},
		{"keep none", func(c *backup.Config) { c.Dir, c.Keep = "/backup", 0 }, "backup.keep: 0 must be at least 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := backup.DefaultConfig()
			tt.mutate(&c)
			err := c.Validate()
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.want)) {
				t.Errorf("Validate(%+v) = %v, want %q", c, err, tt.want)
			}
		})
	}
}

func TestConfigCheckDir(t *testing.T) {
	data := filepath.Join(t.TempDir(), "kazari")
	tests := []struct {
		dir string
		ok  bool
	}{
		{"", true},
		{data + "-backups", true},
		{filepath.Dir(data), true},
		{data, false},
		{filepath.Join(data, "backups"), false},
	}
	for _, tt := range tests {
		err := backup.Config{Dir: tt.dir}.CheckDir(data)
		if (err == nil) != tt.ok {
			t.Errorf("CheckDir(%q) with data_dir %s = %v, want ok %v", tt.dir, data, err, tt.ok)
		}
	}
}

// A dated backup is a backup directory like any other: it verifies and restores, the second of two too, whose blobs are links to the first's.
func TestDatedBackupVerifiesAndRestores(t *testing.T) {
	in := newInstance(t)
	in.publish(t, "one", map[string]string{"index.html": "<h1>one</h1>", "shared.txt": "in both"})
	clk := &clock{start}
	svc := in.service(backup.Options{Now: clk.now})
	dir := t.TempDir()
	if _, err := svc.WriteDated(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	in.publish(t, "two", map[string]string{"index.html": "<h1>two</h1>", "shared.txt": "in both"})
	clk.t = start.Add(24 * time.Hour)
	sum, err := svc.WriteDated(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	dated := filepath.Join(dir, sum.Name)

	got, err := backup.Verify(t.Context(), dated, verifyOptions(t))
	if err != nil {
		t.Fatalf("Verify of a dated backup: %v", err)
	}
	want := backup.Verification{
		BlobsChecked: true, Blobs: 3, Bytes: int64(len("<h1>one</h1>") + len("<h1>two</h1>") + len("in both")),
	}
	if diff := cmp.Diff(want, got); diff != "" || !got.OK() {
		t.Errorf("Verify of a dated backup, OK %v (-want +got):\n%s", got.OK(), diff)
	}

	data := filepath.Join(t.TempDir(), "data")
	if _, err := backup.Restore(dated, data, backup.RestoreOptions{}); err != nil {
		t.Fatalf("Restore of a dated backup: %v", err)
	}
	back := open(t, data)
	for slug, want := range map[string]string{"one": "<h1>one</h1>", "two": "<h1>two</h1>"} {
		if got := back.read(t, slug, "index.html"); got != want {
			t.Errorf("restored %s/index.html = %q, want %q", slug, got, want)
		}
	}
}
