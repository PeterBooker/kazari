// Package dbtemplate gives each test a database file of its own without migrating one for every test: the
// first test that asks builds the file once and every test gets a copy of its bytes. Under the race
// detector, migrating an empty SQLite database costs far more than writing the file it ends up as.
package dbtemplate

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type Template struct {
	build func(ctx context.Context, path string) error

	once sync.Once
	data []byte
	err  error
}

// New's build must leave the file whole: the database closed, with no write-ahead log or journal beside it.
func New(build func(ctx context.Context, path string) error) *Template {
	return &Template{build: build}
}

// Copy requires that path does not exist yet.
func (tp *Template) Copy(t testing.TB, path string) {
	t.Helper()
	tp.once.Do(func() { tp.data, tp.err = tp.make(t) })
	if tp.err != nil {
		t.Fatalf("build the database template: %v", tp.err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		t.Fatalf("copy the database template: %v", err)
	}
	_, err = f.Write(tp.data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatalf("copy the database template to %s: %v", path, err)
	}
}

// make builds the template in a directory of the first test to ask, and returns its bytes, which outlive
// that directory.
func (tp *Template) make(t testing.TB) ([]byte, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "template.db")
	if err := tp.build(t.Context(), path); err != nil {
		return nil, err
	}
	for _, side := range []string{"-wal", "-journal"} {
		if fi, err := os.Stat(path + side); err == nil && fi.Size() > 0 {
			return nil, fmt.Errorf("build left %d bytes in %s%s: the database is not closed", fi.Size(), filepath.Base(path), side)
		}
	}
	return os.ReadFile(path)
}
