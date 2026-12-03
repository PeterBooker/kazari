package site

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/theme"
	"github.com/PeterBooker/kazari/internal/views"
)

// maxMarkdownSize is the largest Markdown file that is rendered: a larger
// one would take long to render and is sent as stored.
const maxMarkdownSize = 1 << 20

//go:embed pages/markdown.html
var markdownPageHTML string

var markdownPage = template.Must(theme.Templates().New("markdown").Parse(markdownPageHTML))

// markdownTag follows a file's hash in the ETag of its rendering. It changes
// with the page around the document, so a release that restyles the page is
// not answered from what a browser kept of the last one.
var markdownTag = func() string {
	sum := sha256.Sum256([]byte(markdownPageHTML + string(theme.Prose())))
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

// serveMarkdown answers r with f rendered as a page.
func (h *handler) serveMarkdown(w http.ResponseWriter, r *http.Request, p *artifact.Published, access views.Access, pinned bool, f artifact.File) {
	src := source{tag: f.Hash + markdownTag, key: f.Hash + markdownTag + "/" + path.Base(f.Path)}
	page, err := h.markdownPage(r.Context(), src.key, f)
	if err != nil {
		h.internalError(w, r, fmt.Errorf("render %s/%s: %w", p.Slug, f.Path, err))
		return
	}
	src.body = page

	h.setCommonHeaders(w, p, pinned)
	hdr := w.Header()
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("ETag", `"`+src.tag+`"`)
	if !p.Indexable {
		hdr.Set("X-Robots-Tag", "noindex")
	}
	if h.opts.Views != nil {
		h.opts.Views.Record(r, views.Hit{ArtifactID: p.ArtifactID, Path: f.Path, Access: access,
			IP: middleware.ClientIP(r), UA: r.Header.Get("User-Agent")})
	}
	if h.comp != nil && len(page) >= minCompressSize && len(page) <= maxCompressSize {
		hdr.Add("Vary", "Accept-Encoding")
		if h.serveEncoded(w, r, p, f, src) {
			return
		}
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(page))
}

// markdownPage returns f rendered, from the cache of encoded files when
// there is one.
func (h *handler) markdownPage(ctx context.Context, key string, f artifact.File) ([]byte, error) {
	render := func(ctx context.Context) ([]byte, error) {
		rc, err := h.blobs.Open(ctx, f.Hash)
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		data, err := io.ReadAll(io.LimitReader(rc, maxMarkdownSize))
		if err != nil {
			return nil, err
		}
		return renderMarkdown(data, path.Base(f.Path))
	}
	if h.comp == nil {
		return render(ctx)
	}
	return h.comp.rendered(ctx, key, render)
}

// renderMarkdown returns a page that holds the document in src. The page is
// titled by the document's first heading, else by name.
func renderMarkdown(src []byte, name string) ([]byte, error) {
	doc := markdownRenderer.Parser().Parse(text.NewReader(src))
	var body bytes.Buffer
	if err := markdownRenderer.Renderer().Render(&body, src, doc); err != nil {
		return nil, err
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
	}{title, template.HTML(body.String())})
	if err != nil {
		return nil, err
	}
	return page.Bytes(), nil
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
