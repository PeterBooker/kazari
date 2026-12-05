package site

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"io"
	"net/http"
	"strconv"

	xhtml "golang.org/x/net/html"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/headers"
)

// ReviewScriptPath is where a page under review finds the script of the comment
// layer, and ReviewStylePath its styles.
const (
	ReviewScriptPath = ReservedPrefix + "review.js"
	ReviewStylePath  = ReservedPrefix + "review.css"
)

// maxTokenBuffer bounds one token of a page whose end is looked for. A page
// with a longer one gets the script after its last byte.
const maxTokenBuffer = 8 << 20

// Cached offsets: a number each, for the pages reviewed lately.
const (
	bodyEndEntries = 2048
	bodyEndBytes   = bodyEndEntries * 96
)

// reviewScript is the one tag a page under review gains: the script of
// the comment layer, which reads from it the stored file the page was made
// from. A comment is kept by that file, whatever address showed it.
func reviewScript(file string) []byte {
	return []byte(`<script src="` + ReviewScriptPath + `" defer data-kazari-file="` + template.HTMLEscapeString(file) + `"></script>`)
}

// reviewETag is the ETag of the page with tag base once script is added to
// it: another script, or another file behind the page, is another page.
func reviewETag(base string, script []byte) string {
	sum := sha256.Sum256(script)
	return `"` + base + "-rv" + hex.EncodeToString(sum[:4]) + `"`
}

// bodyEnd returns where the last </body> end tag of an HTML document starts,
// as a tokenizer reads it: one in a script, a comment or a text area is no
// tag. It returns -1 for a document without one.
func bodyEnd(r io.Reader) (int64, error) {
	z := xhtml.NewTokenizer(r)
	z.SetMaxBuf(maxTokenBuffer)
	var at, last int64 = 0, -1
	for {
		tt := z.Next()
		raw := int64(len(z.Raw()))
		if tt == xhtml.ErrorToken {
			if err := z.Err(); !errors.Is(err, io.EOF) {
				return -1, err
			}
			return last, nil
		}
		if tt == xhtml.EndTagToken {
			if name, _ := z.TagName(); string(name) == "body" {
				last = at
			}
		}
		at += raw
	}
}

// insertAt is where the review script goes in a document of size bytes:
// before its last </body>, or after its last byte when it has none or
// cannot be read to its end as HTML.
func insertAt(r io.Reader, size int64) int64 {
	off, err := bodyEnd(r)
	if err != nil || off < 0 || off > size {
		return size
	}
	return off
}

// reviewOffset returns where the review script goes in the stored file f,
// which rc reads from its start.
func (h *handler) reviewOffset(f artifact.File, rc io.ReadSeeker) (int64, error) {
	if off, ok := h.bodyEnds.Get(f.Hash); ok {
		return off, nil
	}
	off := insertAt(rc, f.Size)
	if _, err := rc.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	h.bodyEnds.Add(f.Hash, off, 96)
	return off, nil
}

// serveReviewed answers r with the page src holds, size bytes of HTML, and
// the review script at off. Every byte of the page is sent as it is. The
// answer is a page of its own, with its own ETag, never a range and never
// encoded: a page is under review for a while, and most are read by a few
// people then. A status other than 200 is sent without a validator.
func (h *handler) serveReviewed(w http.ResponseWriter, r *http.Request, p *artifact.Published, pinned bool, own []headers.Header,
	status int, ct, base string, script []byte, src io.Reader, size, off int64) {
	hdr := w.Header()
	layerCSP := func() {
		if at, ok := ParseHost(r.Host, h.opts.BaseDomain); ok {
			if policy := h.reviewCSP(p, at.Label()); policy != "" {
				hdr.Set("Content-Security-Policy", policy)
			}
		}
	}
	if status == http.StatusOK {
		h.setCommonHeaders(w, p, pinned)
		layerCSP()
		h.setPageHeaders(hdr, r, p, pinned, own)
		// The layer goes when the artifact's switch is thrown, so the page
		// that carries it is asked for again on every load, whatever the
		// version's own headers say of its cache.
		if !p.Gated() {
			hdr.Set("Cache-Control", cacheLatest)
		}
		etag := reviewETag(base, script)
		hdr.Set("ETag", etag)
		if inm := r.Header.Values("If-None-Match"); len(inm) > 0 && noneMatch(inm, etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	} else {
		h.setErrorHeaders(w, p)
		layerCSP()
	}
	hdr.Set("Content-Type", ct)
	hdr.Set("Content-Length", strconv.FormatInt(size+int64(len(script)), 10))
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.CopyN(w, src, off); err != nil {
		return
	}
	if _, err := w.Write(script); err != nil {
		return
	}
	_, _ = io.Copy(w, src)
}
