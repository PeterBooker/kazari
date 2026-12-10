package account

import (
	"io/fs"
	"os"
	"testing"

	"github.com/PeterBooker/kazari/internal/theme/themetest"
)

// A file the embed pattern misses would render from a checkout and be missing from a release.
func TestEveryTemplateIsEmbedded(t *testing.T) {
	err := fs.WalkDir(os.DirFS("."), "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if _, err := fs.Stat(templateFS, path); err != nil {
			t.Errorf("%s is not embedded: the go:embed pattern takes templates/*.html", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The theme's script shows a failure's message while the focus stays on the button that was
// pressed, so only an alert is read out.
func TestScriptErrorsAreAlerts(t *testing.T) {
	silent, err := themetest.Unannounced(templateFS)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range silent {
		t.Errorf(`%s is shown by the theme's script after a failure, and has no role="alert"`, tag)
	}
}
