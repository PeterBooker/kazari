package signin

import (
	"bytes"
	"embed"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/PeterBooker/kazari/internal/middleware"
	"github.com/PeterBooker/kazari/internal/passkey"
	"github.com/PeterBooker/kazari/internal/theme"
)

//go:embed templates/pages.html
var templateFS embed.FS

// Pages renders every page of the MCP host, the sign-in host's and the authorization server's alike, under one strict policy.
type Pages struct {
	tmpl   *template.Template
	assets theme.Assets
	// foot names the MCP host so a person sees which host they type a password on.
	foot string
	log  *slog.Logger
}

// origin is the MCP host's; fsys pages may use the "message" and "alert" templates. log reports a page that fails to render.
func NewPages(origin string, log *slog.Logger, fsys fs.FS, patterns ...string) *Pages {
	foot := origin
	if u, err := url.Parse(origin); err == nil && u.Host != "" {
		foot = u.Host
	}
	tmpl := template.Must(theme.Templates().ParseFS(templateFS, "templates/pages.html"))
	if fsys != nil {
		tmpl = template.Must(tmpl.ParseFS(fsys, patterns...))
	}
	return &Pages{tmpl: tmpl, assets: theme.URLs(PathAssets), foot: foot, log: log}
}

type view struct {
	Page theme.Page
	Foot string
	V    any
}

type Titled interface{ TabTitle() string }

// formTarget is where the form sends the browser if that is another origin.
func (p *Pages) Render(w http.ResponseWriter, status int, name string, data any, formTarget string) {
	title := "Sign out"
	if t, ok := data.(Titled); ok {
		title = t.TabTitle()
	}
	var buf bytes.Buffer
	v := view{Page: theme.Page{Title: title, Assets: p.assets}, Foot: p.foot, V: data}
	if err := p.tmpl.ExecuteTemplate(&buf, name, v); err != nil {
		p.log.Error("signin: render page", "page", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", middleware.PageCSPFor(formTarget))
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (p *Pages) Message(w http.ResponseWriter, status int, title, msg, detail string) {
	p.Render(w, status, "message", messagePage{Title: title, Message: msg, Detail: detail}, "")
}

// Failed says nothing about the cause.
func (p *Pages) Failed(w http.ResponseWriter) {
	p.Message(w, http.StatusInternalServerError, "Something went wrong", "Please try again later.", "")
}

type messagePage struct {
	Title, Message, Detail string
}

func (m messagePage) TabTitle() string { return m.Title }

// signInPage is for an instance without an identity provider.
type signInPage struct {
	Title        string
	Lede         string
	Site         string // origin of an artifact host, in place of Lede
	Password     bool   // the password form; else the API-key form
	Switch       string // the address of the other form, "" when there is none
	Recover      string // the recovery-code page, "" when there is none
	Passkey      *passkey.Ceremony
	PasskeyError string
	Lifetime     string // of a session, e.g. "12 hours"
	Within       string // the time a host waits for its sign-in, "" for an authorization request
	Host         string
	Path         string
	Nonce        string
	// KeyConsent offers the consent page that takes an API key instead of a sign-in.
	RequestID  string
	KeyConsent bool
	Login      string // what the person typed, shown again after a refusal
	Error      string
	Notice     string

	formTarget string // where the browser goes on to, for the CSP
}

func (p signInPage) TabTitle() string { return p.Title }

type handoffPage struct {
	Handle string
	Code   string
	Host   string
	Path   string
	Nonce  string
}

func (p handoffPage) TabTitle() string { return "Continue as " + p.Handle }

type confirmPage struct {
	Handle string
	Site   string
	Host   string
	Path   string
	Nonce  string
}

func (p confirmPage) TabTitle() string { return "Sign in as " + p.Handle }
