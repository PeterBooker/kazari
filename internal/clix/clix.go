// Package clix is what a client command needs to talk to a Kazari instance and print
// what it says: the IO kong binds for every command, the user API client, tables and
// time that server text cannot break, and the errors that pick the exit code.
package clix

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/errcode"
)

// IO is what a command reads and writes besides its arguments.
type IO struct {
	Ctx    context.Context
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// JSON prints the response as JSON instead of text.
	JSON bool
}

// Emit prints v as JSON with --json, else what text writes.
func (o *IO) Emit(v any, text func(w io.Writer) error) error {
	if o.JSON {
		return o.PrintJSON(v)
	}
	return text(o.Stdout)
}

func (o *IO) PrintJSON(v any) error {
	enc := json.NewEncoder(o.Stdout)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Errorf("encode output: %w", err)
	}
	return nil
}

// UserAPI is the user API client; kong builds it from the settings when a command runs.
type UserAPI struct{ *apiclient.Client }

// AdminAPI is the admin API client, over the admin socket or with the admin token; kong builds it as UserAPI.
type AdminAPI struct{ *apiclient.Client }

// NearSlug adds a hint naming the closest slug to a not-found error: most misses are typos.
func (o *IO) NearSlug(err error, cl UserAPI, slug string) error {
	if !apiclient.IsCode(err, errcode.NotFound) {
		return err
	}
	l, lerr := cl.List(o.Ctx, apiclient.ListParams{Mine: "any", Deleted: "include", Limit: 200})
	if lerr != nil {
		return err
	}
	best, bestDist := "", 3
	for _, a := range l.Items {
		if d := editDistance(slug, a.Slug); d < bestDist {
			best, bestDist = a.Slug, d
		}
	}
	if best == "" {
		return err
	}
	return WithHints(err, fmt.Sprintf("did you mean %s?", best))
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// UsageError makes the command exit 2.
type UsageError struct{ Msg string }

func (e *UsageError) Error() string { return e.Msg }

func Usagef(format string, args ...any) error {
	return &UsageError{Msg: fmt.Sprintf(format, args...)}
}

// HintError adds lines printed after the error.
type HintError struct {
	Err   error
	Hints []string
}

func (e *HintError) Error() string { return e.Err.Error() }
func (e *HintError) Unwrap() error { return e.Err }

func WithHints(err error, hints ...string) error {
	if err == nil || len(hints) == 0 {
		return err
	}
	return &HintError{Err: err, Hints: hints}
}

// Table keeps each cell on its line and in its column and passes it through
// TermSafe, since members wrote the text.
type Table struct{ w *tabwriter.Writer }

func NewTable(w io.Writer) *Table { return NewTablePadded(w, 2) }

func NewTablePadded(w io.Writer, padding int) *Table {
	return &Table{tabwriter.NewWriter(TermSafe(w), 0, 0, padding, ' ', 0)}
}

func (t *Table) Row(cells ...any) {
	parts := make([]string, len(cells))
	for i, c := range cells {
		parts[i] = OneLine(fmt.Sprint(c))
	}
	fmt.Fprintln(t.w, strings.Join(parts, "\t"))
}

func (t *Table) Flush() error { return t.w.Flush() }

// TermSafe replaces control characters except tab and newline, and bidi controls,
// with U+FFFD so server text cannot drive or reorder the terminal. Writes must not
// split a UTF-8 sequence: tabwriter writes whole cells and fmt.Fprintf one Write per
// call.
func TermSafe(w io.Writer) io.Writer { return termSafe{w} }

type termSafe struct{ w io.Writer }

func (t termSafe) Write(p []byte) (int, error) {
	if !strings.ContainsFunc(string(p), unsafeRune) && utf8.Valid(p) {
		return t.w.Write(p)
	}
	clean := strings.Map(func(r rune) rune {
		if unsafeRune(r) {
			return utf8.RuneError
		}
		return r
	}, string(p))
	if _, err := io.WriteString(t.w, clean); err != nil {
		return 0, err
	}
	return len(p), nil
}

func unsafeRune(r rune) bool {
	switch {
	case r == '\t' || r == '\n':
		return false
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f: // C0, DEL, C1
		return true
	case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069: // bidi embeddings, overrides, isolates
		return true
	}
	return false
}

// OneLine keeps a cell from shifting columns or faking rows. tabwriter ends a cell
// at a vertical tab and a line at a form feed before TermSafe sees them, so white-
// space controls become spaces here and other controls U+FFFD.
func OneLine(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r':
			return ' '
		case unsafeRune(r):
			return utf8.RuneError
		}
		return r
	}, s)
}

func FmtTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Local().Format(time.RFC3339)
}

// Count is "1 open thread" or "3 open threads".
func Count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}
