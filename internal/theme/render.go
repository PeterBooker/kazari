package theme

import (
	"bytes"
	"html/template"
	"net/http"
	"strconv"
)

// Render writes nothing when the template fails, so the caller can still send an
// error page. Policy headers come from middleware.Pages.
func Render(w http.ResponseWriter, r *http.Request, t *template.Template, name string, status int, data any) error {
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(buf.Len()))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = buf.WriteTo(w)
	}
	return nil
}
