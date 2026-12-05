package theme

import (
	"io/fs"
	"os"
	"strings"
	"testing"
)

// A file the embed pattern misses would work from a checkout and be missing from a release.
func TestEveryFileIsEmbedded(t *testing.T) {
	err := fs.WalkDir(os.DirFS("."), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch {
		case d.IsDir() && path == "testdata":
			return fs.SkipDir
		case d.IsDir(), strings.HasSuffix(path, ".go"):
			return nil
		// Input of site/subset-fonts.sh, never served.
		case path == "fonts/japanese.txt":
			return nil
		}
		if _, err := fs.Stat(files, path); err != nil {
			t.Errorf("%s is not embedded: add it to the go:embed pattern in theme.go", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
