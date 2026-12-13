// Package theme is the look of the pages Kazari renders itself: tokens,
// stylesheet, script, subset fonts and shared templates. Each host serves them
// from its own origin with Handler, so pages run under a 'self'-only policy.
//
// testdata/sample.html and testdata/door.html show every component.
//
// The font holds only the characters found in templates, stylesheets and Go
// files under internal/: after adding one, run site/subset-fonts.sh app.
package theme

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
)

//go:embed css/*.css app.js icon.svg templates.html fonts/*.woff2 fonts/OFL-*.txt
var files embed.FS

// inlineParts are what a page that cannot load the stylesheet inlines.
var (
	sheetParts  = []string{"fonts", "tokens", "core", "door", "app"}
	inlineParts = []string{"tokens", "core", "door"}
	proseParts  = []string{"tokens", "core", "prose"}
)

const (
	immutable = "public, max-age=31536000, immutable"
	// A licence keeps its name, so it cannot be immutable.
	daily = "public, max-age=86400"
)

type asset struct {
	body         []byte
	contentType  string
	cacheControl string
}

// A missing embedded file is a build fault, so init panics.
var (
	assets = map[string]asset{}
	// Named by content hash, so a new build never meets a cached old file.
	cssName, jsName, iconName string
	inline, prose             template.CSS
	shared                    *template.Template
)

func init() {
	fonts, err := fs.ReadDir(files, "fonts")
	if err != nil {
		panic(err)
	}
	hashed := map[string]string{}
	for _, f := range fonts {
		body := read("fonts/" + f.Name())
		if path.Ext(f.Name()) != ".woff2" {
			assets[f.Name()] = asset{body, "text/plain; charset=utf-8", daily}
			continue
		}
		hashed[f.Name()] = add(f.Name(), body, "font/woff2")
	}

	var sheet bytes.Buffer
	for _, part := range sheetParts {
		sheet.Write(read("css/" + part + ".css"))
	}
	css := sheet.String()
	for name, to := range hashed {
		css = strings.ReplaceAll(css, `url("`+name+`")`, `url("`+to+`")`)
	}
	cssName = add("theme.css", []byte(css), "text/css; charset=utf-8")
	jsName = add("app.js", read("app.js"), "text/javascript; charset=utf-8")
	iconName = add("icon.svg", read("icon.svg"), "image/svg+xml")

	// Every gate page carries the block, so it travels without comments.
	bare := block(inlineParts)
	inline = template.CSS(bare)
	prose = template.CSS(block(proseParts))

	shared = template.Must(template.New("theme").Parse(string(read("templates.html"))))
	template.Must(shared.New("theme/inline").Parse("<style>" + bare + "</style>"))
	template.Must(shared.New("theme/prose").Parse("<style>" + string(prose) + "</style>"))
}

func block(parts []string) string {
	var b bytes.Buffer
	for _, part := range parts {
		b.Write(read("css/" + part + ".css"))
	}
	return strings.TrimSpace(cssComment.ReplaceAllString(b.String(), ""))
}

var cssComment = regexp.MustCompile(`(?s)/\*.*?\*/[ \t]*\n?`)

func read(name string) []byte {
	b, err := files.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return b
}

// add registers body under name with a content hash before the extension and
// returns that name.
func add(name string, body []byte, contentType string) string {
	sum := sha256.Sum256(body)
	ext := path.Ext(name)
	hashed := strings.TrimSuffix(name, ext) + "." + hex.EncodeToString(sum[:6]) + ext
	assets[hashed] = asset{body, contentType, immutable}
	return hashed
}

// The stylesheet finds the fonts beside it.
type Assets struct {
	CSS, JS string
	// Icon avoids a browser asking every host for /favicon.ico.
	Icon string
}

// URLs returns the addresses Handler(prefix) serves, such as /assets/theme.3f2a1b9c0d4e.css.
func URLs(prefix string) Assets {
	prefix = slashed(prefix)
	return Assets{CSS: prefix + cssName, JS: prefix + jsName, Icon: prefix + iconName}
}

// Handler serves under prefix such as "/assets/". Hashed files are immutable,
// overriding the control hosts' no-store default.
func Handler(prefix string) http.Handler {
	prefix = slashed(prefix)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutPrefix(r.URL.Path, prefix)
		a, found := assets[name]
		if !ok || !found {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		h.Set("Content-Type", a.contentType)
		h.Set("Content-Length", strconv.Itoa(len(a.body)))
		h.Set("Cache-Control", a.cacheControl)
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodHead {
			return
		}
		_, _ = w.Write(a.body)
	})
}

func slashed(prefix string) string {
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return prefix
}

// Inline is the tokens and front-door rules as one block, for pages on an
// artifact host, which serves only the artifact's files. It names no font file,
// so the system fonts apply. "theme/inline" is the same in a style element.
func Inline() template.CSS { return inline }

// Prose is Inline for a Markdown document; "theme/prose" is the same in a style
// element, for an element with class "prose".
func Prose() template.CSS { return prose }

type Page struct {
	Title  string // "<Title> · Kazari" in the tab
	Assets Assets
}

type Link struct {
	Label, Href string
	Current     bool
}

// Form is a POST the shell renders as a button.
type Form struct {
	Action string
	Hidden map[string]string
}

type Shell struct {
	Page
	Home    string // where the mark links to
	Host    string // under the wordmark, such as art.example.com; may be empty
	Label   string // names the navigation for screen readers, such as "Dashboard"
	Nav     []Link
	Person  string // the signed-in person's name
	Detail  string // under the name, such as "ana · admin"
	SignOut Form   // no button when Action is empty
}

// Templates returns a new set of the shared definitions to parse pages into:
//
//	theme/head        the document up to </head>; takes a Page
//	theme/mark        the 24 ticks of the year, gentian's the long one
//	theme/brand       the mark and the wordmark
//	theme/door        theme/head and theme/door-open; takes a Page
//	theme/door-open   <body> up to the open card of a front-door page
//	theme/door-close  closes it; takes the line under the card, or ""
//	theme/shell       the document up to the open <main> of the app shell; takes a Shell
//	theme/shell-close closes it
//	theme/inline      a style element holding Inline
//	theme/chart       a line chart with labelled axes; takes a Chart
//	icon/<name>       a 24px line icon in currentColor: alert, check, copy, arrow,
//	                  external, search, key, link, clock, download, plus, bin, lock
func Templates() *template.Template {
	return template.Must(shared.Clone())
}
