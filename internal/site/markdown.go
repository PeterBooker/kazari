package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"path"
	"runtime/debug"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/headers"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/theme"
	"github.com/PeterBooker/kazari/internal/views"
)

// What bounds a rendering. goldmark has no limits of its own, and some
// shapes of text cost it time or memory far beyond their size: quotes and
// lists nested on one line, brackets that open no link, emphasis and code
// markers that close nothing, and table rows it pads to the width of their
// header.
// The bounds below refuse the shapes that are known, and markdownBudget
// ends the wait for any other. A file outside these bounds is sent
// as stored.
const (
	// maxMarkdownSize is the largest file that is rendered.
	maxMarkdownSize = 256 << 10
	// maxMarkdownPage is the largest document a file may render to.
	maxMarkdownPage = 3 << 20
	// maxMarkdownNesting is how many quotes and list items one line may open.
	maxMarkdownNesting = 32
	// maxMarkdownCells bounds the cells of a file's tables: its widest row
	// times its rows.
	maxMarkdownCells = 50_000
	// maxMarkdownBrackets bounds the opening brackets of a file, each of
	// which may be read against the others: links, images, footnotes and
	// task items all spend one.
	maxMarkdownBrackets = 5000
	// maxMarkdownMarkers bounds the emphasis and code markers (*, _, ~
	// and `) of one run of text, each of which may be read against the
	// others.
	maxMarkdownMarkers = 4000
	// markdownBudget is how long a request waits for a rendering. One that
	// takes longer cannot be stopped: it keeps its slot until it ends, and
	// its file is sent as stored from then on.
	markdownBudget = 2 * time.Second
	// markdownRenders is how many files are rendered at once, one that
	// outran markdownBudget included. A request that finds them taken gets
	// the file as stored and does not wait.
	markdownRenders = 1
)

//go:embed pages/markdown.html
var markdownPageHTML string

var markdownPage = template.Must(theme.Templates().New("markdown").Parse(markdownPageHTML))

// markdownRevision is raised by hand when a change here alters the HTML a
// file renders to.
const markdownRevision = "1"

// markdownTag follows a file's hash in the ETag of its rendering. It changes
// with the page around the document and with the renderer, so a release
// that restyles the page or renders differently is not answered from what a
// browser kept of the last one.
var markdownTag = func() string {
	var renderer strings.Builder
	renderer.WriteString(markdownRevision)
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/yuin/goldmark" {
				renderer.WriteString(dep.Version)
			}
		}
	}
	sum := sha256.Sum256([]byte(markdownPageHTML + string(theme.Prose()) + renderer.String()))
	return "-md" + hex.EncodeToString(sum[:4])
}()

// Raw HTML in a file is left out and links are limited to safe schemes,
// goldmark's defaults: the page is the instance's look around someone's
// text. Cells are aligned by attribute, which needs no inline style.
var markdownRenderer = goldmark.New(
	goldmark.WithExtensions(
		extension.NewTable(extension.WithTableCellAlignMethod(extension.TableCellAlignAttribute)),
		extension.Strikethrough, extension.Linkify, extension.TaskList, extension.Footnote,
	),
	goldmark.WithParserOptions(parser.WithAutoHeadingID()),
)

// markdown reports whether f is a Markdown file small enough to render.
func markdown(f artifact.File) bool {
	switch strings.ToLower(path.Ext(f.Path)) {
	case ".md", ".markdown":
		return f.Size <= maxMarkdownSize
	}
	return false
}

// wantsHTML reports whether an Accept field asks for a page: it names
// text/html, and gives it no less weight than Markdown itself. A browser
// that opens an address does; a script that fetches a file, with */* or no
// field at all, gets the file.
func wantsHTML(values []string) bool {
	page, file := -1.0, -1.0
	for _, v := range values {
		for item := range strings.SplitSeq(v, ",") {
			mediaType, params, _ := strings.Cut(item, ";")
			var slot *float64
			switch strings.ToLower(strings.TrimSpace(mediaType)) {
			case "text/html":
				slot = &page
			case "text/markdown":
				slot = &file
			default:
				continue
			}
			if q, ok := weight(params); ok {
				*slot = max(*slot, q)
			}
		}
	}
	return page > 0 && page >= file
}

// serveMarkdown answers r with f rendered as a page. It reports false,
// having written nothing, when the file is to be sent as stored: it is
// outside what is rendered, or every rendering slot is taken.
func (h *handler) serveMarkdown(w http.ResponseWriter, r *http.Request, p *artifact.Published, access views.Access, pinned bool, f artifact.File, own []headers.Header) bool {
	src := source{tag: f.Hash + markdownTag, key: f.Hash + markdownTag + "/" + path.Base(f.Path)}
	hdr := w.Header()
	if h.reviewed(p) {
		page, ok, err := h.markdownPage(r.Context(), p, src.key, f)
		if err != nil {
			h.internalError(w, r, fmt.Errorf("render %s/%s: %w", p.Slug, f.Path, err))
			return true
		}
		if !ok {
			return false
		}
		size := int64(len(page))
		h.serveReviewed(w, r, p, pinned, own, http.StatusOK, "text/html; charset=utf-8", src.tag, reviewScript(f.Path),
			bytes.NewReader(page), size, insertAt(bytes.NewReader(page), size))
		return true
	}
	// Ahead of rendering: whoever holds the page's ETag was sent the page.
	if inm := r.Header.Values("If-None-Match"); len(inm) > 0 {
		if etag, ok := h.markdownETag(r, inm, src); ok {
			h.setCommonHeaders(w, p, pinned)
			h.revalidatePage(hdr, p, pinned)
			h.setPageHeaders(hdr, r, p, pinned, own)
			if h.comp != nil {
				hdr.Add("Vary", "Accept-Encoding")
			}
			hdr.Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return true
		}
	}
	page, ok, err := h.markdownPage(r.Context(), p, src.key, f)
	if err != nil {
		h.internalError(w, r, fmt.Errorf("render %s/%s: %w", p.Slug, f.Path, err))
		return true
	}
	if !ok {
		return false
	}
	src.body = page

	h.setCommonHeaders(w, p, pinned)
	h.revalidatePage(hdr, p, pinned)
	h.setPageHeaders(hdr, r, p, pinned, own)
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("ETag", `"`+src.tag+`"`)
	if h.opts.Views != nil {
		h.opts.Views.Record(r, views.Hit{ArtifactID: p.ArtifactID, Path: f.Path, Access: access,
			IP: middleware.ClientIP(r), UA: r.Header.Get("User-Agent")})
	}
	if h.comp != nil && len(page) >= minCompressSize {
		hdr.Add("Vary", "Accept-Encoding")
		if h.serveEncoded(w, r, p, f, src) {
			return true
		}
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(page))
	return true
}

// markdownETag returns the ETag of the page, plain or in a coding the
// client accepts, that an If-None-Match names.
func (h *handler) markdownETag(r *http.Request, inm []string, src source) (string, bool) {
	if etag := `"` + src.tag + `"`; noneMatch(inm, etag) {
		return etag, true
	}
	if h.comp == nil {
		return "", false
	}
	acc := parseAcceptEncoding(r.Header.Values("Accept-Encoding"))
	for _, cd := range codings {
		if etag := codingETag(src.tag, cd); acc.of(cd.name) > 0 && noneMatch(inm, etag) {
			return etag, true
		}
	}
	return "", false
}

// markdownPage returns f rendered, from the cache of encoded files when
// there is one, which also remembers a file that is not rendered. ok is
// false for such a file, and when every rendering slot is taken.
func (h *handler) markdownPage(ctx context.Context, p *artifact.Published, key string, f artifact.File) (page []byte, ok bool, err error) {
	render := func(ctx context.Context) ([]byte, error) {
		select {
		case h.renders <- struct{}{}:
		default:
			return nil, errBusy
		}
		data, err := h.readMarkdown(ctx, f)
		if err != nil {
			<-h.renders
			return nil, err
		}
		done := make(chan []byte, 1)
		go func() {
			// The slot is this goroutine's: a rendering that outruns the
			// budget still runs, and must count against the next one.
			defer func() { <-h.renders }()
			defer func() {
				if r := recover(); r != nil {
					h.log.ErrorContext(ctx, "site: render markdown", "slug", p.Slug, "path", f.Path, "panic", r)
					done <- nil
				}
			}()
			page, _ := h.render(data, path.Base(f.Path))
			done <- page
		}()
		budget := time.NewTimer(markdownBudget)
		defer budget.Stop()
		select {
		case page := <-done:
			// An empty page stands for a file that is not rendered.
			return page, nil
		case <-budget.C:
			h.log.WarnContext(ctx, "site: a Markdown file took too long to render and is sent as stored",
				"slug", p.Slug, "path", f.Path, "budget", markdownBudget)
			return nil, nil
		}
	}
	if h.comp == nil {
		page, err = render(ctx)
	} else {
		page, err = h.comp.rendered(ctx, key, render)
	}
	if errors.Is(err, errBusy) {
		return nil, false, nil
	}
	return page, len(page) > 0, err
}

func (h *handler) readMarkdown(ctx context.Context, f artifact.File) ([]byte, error) {
	rc, err := h.blobs.Open(ctx, f.Hash)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxMarkdownSize+1))
}

// MarkdownPage returns the page a file named name with the content src is
// served as when a browser opens it, and false for a file that is served as
// stored: one that is no Markdown, or outside what is rendered.
func MarkdownPage(name string, src []byte) ([]byte, bool) {
	if !markdown(artifact.File{Path: name, Size: int64(len(src))}) {
		return nil, false
	}
	return renderMarkdown(src, path.Base(name))
}

// renderMarkdown returns a page that holds the document in src, titled by
// the document's first heading, else by name. It reports false for a text
// outside the bounds of what is rendered.
func renderMarkdown(src []byte, name string) ([]byte, bool) {
	if len(src) > maxMarkdownSize || !renderable(src) {
		return nil, false
	}
	doc := markdownRenderer.Parser().Parse(text.NewReader(src))
	body := capped{max: maxMarkdownPage}
	if err := markdownRenderer.Renderer().Render(&body, src, doc); err != nil {
		return nil, false
	}
	title := name
	if h := firstHeading(doc, src); h != "" {
		title = h
	}
	// The body is not escaped again: goldmark escaped the text and left the
	// file's own HTML out.
	var page bytes.Buffer
	err := markdownPage.Execute(&page, struct {
		Title string
		Body  template.HTML
	}{title, template.HTML(body.buf.String())})
	if err != nil {
		return nil, false
	}
	return page.Bytes(), true
}

// capped is a buffer that refuses to grow past max.
type capped struct {
	buf bytes.Buffer
	max int
}

var errTooLong = errors.New("site: the document renders to more than is kept")

func (c *capped) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.max {
		return 0, errTooLong
	}
	return c.buf.Write(p)
}

// renderable reports whether src is within the shapes that are rendered
// (see maxMarkdownSize).
func renderable(src []byte) bool {
	if bytes.Count(src, []byte("[")) > maxMarkdownBrackets {
		return false
	}
	var (
		widest, rows int // of the lines with a pipe
		markers      int // of the run of text being read
	)
	for line := range bytes.Lines(src) {
		text := bytes.TrimSpace(line)
		if nesting(text) > maxMarkdownNesting {
			return false
		}
		if n := bytes.Count(text, []byte("|")); n > 0 {
			rows++
			widest = max(widest, n+1)
		}
		if len(text) == 0 || startsBlock(line) {
			markers = 0
		}
		for _, c := range text {
			if c == '*' || c == '_' || c == '~' || c == '`' {
				markers++
			}
		}
		if markers > maxMarkdownMarkers {
			return false
		}
	}
	return widest*rows <= maxMarkdownCells
}

// startsBlock reports whether line always ends the paragraph before it,
// wherever it stands: a heading, a bullet, or the first item of a numbered
// list, indented by less than a code block is. Other lines may carry a
// paragraph on, so their markers count with those before them.
func startsBlock(line []byte) bool {
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	rest := line[indent:]
	if indent > 3 || len(rest) < 2 {
		return false
	}
	switch {
	case rest[0] == '#':
		return true
	case rest[0] == '-' || rest[0] == '+' || rest[0] == '*':
		return rest[1] == ' ' && len(bytes.TrimSpace(rest[2:])) > 0
	case rest[0] == '1' && len(rest) > 2 && (rest[1] == '.' || rest[1] == ')'):
		return rest[2] == ' ' && len(bytes.TrimSpace(rest[3:])) > 0
	}
	return false
}

// nesting counts the quotes and list items a line opens before its text.
func nesting(line []byte) int {
	depth := 0
	for i := 0; i < len(line); {
		c := line[i]
		switch {
		case c == ' ' || c == '\t':
			i++
		case c == '>':
			depth++
			i++
		case (c == '-' || c == '+' || c == '*') && i+1 < len(line) && (line[i+1] == ' ' || line[i+1] == '\t'):
			depth++
			i += 2
		case c >= '0' && c <= '9':
			j := i
			for j < len(line) && line[j] >= '0' && line[j] <= '9' {
				j++
			}
			if j+1 >= len(line) || (line[j] != '.' && line[j] != ')') || (line[j+1] != ' ' && line[j+1] != '\t') {
				return depth
			}
			depth++
			i = j + 2
		default:
			return depth
		}
	}
	return depth
}

func firstHeading(doc ast.Node, src []byte) string {
	for n := doc.FirstChild(); n != nil; n = n.NextSibling() {
		if h, ok := n.(*ast.Heading); ok {
			return strings.Join(strings.Fields(nodeText(h, src)), " ")
		}
	}
	return ""
}

func nodeText(n ast.Node, src []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch t := c.(type) {
		case *ast.Text:
			b.Write(t.Segment.Value(src))
		case *ast.String:
			b.Write(t.Value)
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}
