// Package themetest checks a package's templates against the theme's script: what the script
// shows when something failed must be an alert, or a screen reader says nothing of it.
package themetest

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"strings"

	"github.com/PeterBooker/kazari/internal/theme"
)

var (
	errorTarget = regexp.MustCompile(`querySelector\("\[(data-[a-z-]+-error)\]"\)`)
	openTag     = regexp.MustCompile(`<[a-z][^>]*>`)
)

// Unannounced lists, as file: tag, the elements in the templates under fsys that the theme's
// script shows after a failure and that are not alerts. The script finds such an element by an
// attribute ending in -error. A script that looks none up is an error: no template could fail.
func Unannounced(fsys fs.FS) ([]string, error) {
	rec := httptest.NewRecorder()
	theme.Handler("/").ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, theme.URLs("/").JS, nil))
	var targets []*regexp.Regexp
	for _, m := range errorTarget.FindAllStringSubmatch(rec.Body.String(), -1) {
		targets = append(targets, regexp.MustCompile(`\s`+regexp.QuoteMeta(m[1])+`[\s=>]`))
	}
	if len(targets) == 0 {
		return nil, errors.New("the theme's script looks up no element by an attribute ending in -error")
	}
	var out []string
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || path.Ext(name) != ".html" {
			return err
		}
		body, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		for _, tag := range openTag.FindAllString(string(body), -1) {
			for _, target := range targets {
				if target.MatchString(tag) && !strings.Contains(tag, ` role="alert"`) {
					out = append(out, name+": "+tag)
					break
				}
			}
		}
		return nil
	})
	return out, err
}
