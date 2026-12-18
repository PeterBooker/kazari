// Package apiclient is the client of Kazari's user and admin APIs that the CLI uses.
package apiclient

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/buildinfo"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

const maxErrorBody = 64 << 10

// Retries on 429 or 503 honour Retry-After, capped at maxRetryWait.
const (
	maxRetries     = 2
	maxRetryWait   = 30 * time.Second
	defaultBackoff = time.Second
)

// Safe for concurrent use.
type Client struct {
	base      string
	token     string
	hc        *http.Client
	userAgent string
	host      string
	local     bool
	sleep     func(context.Context, time.Duration) error
	now       func() time.Time
}

type Options struct {
	// nil means http.DefaultClient.
	HTTP *http.Client
	// Host is the first label this client is meant for: api (default) or admin; an
	// error suggests the other when the URL names it.
	Host string
	// Local marks the admin Unix socket client, which reaches this host only.
	Local bool
	// nil waits on a timer.
	Sleep func(context.Context, time.Duration) error
	// nil means time.Now.
	Now func() time.Time
}

// baseURL is the host root, without /v1. An empty token sends no Authorization.
func New(baseURL, token string, opts Options) *Client {
	c := &Client{
		base:      strings.TrimRight(baseURL, "/"),
		token:     token,
		hc:        opts.HTTP,
		userAgent: "kazari-cli/" + buildinfo.Get().Version,
		host:      cmp.Or(opts.Host, "api"),
		local:     opts.Local,
		sleep:     opts.Sleep,
		now:       opts.Now,
	}
	if c.hc == nil {
		c.hc = http.DefaultClient
	}
	if c.sleep == nil {
		c.sleep = SleepContext
	}
	if c.now == nil {
		c.now = time.Now
	}
	return c
}

func (c *Client) Local() bool { return c.local }

func SleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// A body that is not an wire.ErrorResponse becomes code "http_<status>".
type HTTPError struct {
	Status int
	Err    wire.Error
}

func (e *HTTPError) Error() string { return e.Err.Code + ": " + e.Err.Message }

func (e *HTTPError) Unwrap() error { return &e.Err }

func IsCode(err error, code string) bool {
	he, ok := errors.AsType[*HTTPError](err)
	return ok && he.Err.Code == code
}

// path is already escaped and relative to /v1.
type request struct {
	method      string
	path        string
	query       url.Values
	body        io.Reader
	contentType string
	header      http.Header
	// replay gives the body again for a retry; nil when it cannot be resent.
	replay func() io.Reader
}

// retryable: a read, or a write that names the version it expects, which the server
// refuses rather than repeats.
func (r request) retryable() bool {
	switch r.method {
	case http.MethodGet, http.MethodHead:
		return true
	}
	return r.replay != nil && r.header.Get("If-Match") != ""
}

func (c *Client) send(ctx context.Context, r request) (*http.Response, error) {
	u := c.base + "/v1" + r.path
	if len(r.query) > 0 {
		u += "?" + r.query.Encode()
	}
	for attempt := 0; ; attempt++ {
		body := r.body
		if attempt > 0 && r.replay != nil {
			body = r.replay()
		}
		req, err := http.NewRequestWithContext(ctx, r.method, u, body)
		if err != nil {
			return nil, fmt.Errorf("build %s %s: %w", r.method, r.path, err)
		}
		maps.Copy(req.Header, r.header)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "application/json")
		if r.contentType != "" {
			req.Header.Set("Content-Type", r.contentType)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", r.method, r.path, err)
		}
		if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
			return resp, nil
		}
		busy := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable
		if busy && attempt < maxRetries && r.retryable() {
			wait := retryAfter(resp.Header.Get("Retry-After"), c.now())
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorBody))
			resp.Body.Close()
			if err := c.sleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}
		defer resp.Body.Close()
		return nil, c.decodeError(resp)
	}
}

func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	d := defaultBackoff
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		d = time.Duration(n) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	return min(max(d, 0), maxRetryWait)
}

func (c *Client) do(ctx context.Context, r request, out any) error {
	resp, err := c.send(ctx, r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s %s response: %w", r.method, r.path, err)
	}
	return nil
}

// Call sends in as JSON, when not nil, to path under the API root and decodes the answer into a T.
func Call[T any](ctx context.Context, c *Client, method, path string, query url.Values, in any) (*T, error) {
	return call[T](ctx, c, method, path, query, nil, in)
}

func call[T any](ctx context.Context, c *Client, method, path string, query url.Values, header http.Header, in any) (*T, error) {
	var out T
	if err := c.doJSON(ctx, method, path, query, header, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func send[T any](ctx context.Context, c *Client, r request) (*T, error) {
	var out T
	if err := c.do(ctx, r, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, query url.Values, header http.Header, in, out any) error {
	r := request{method: method, path: path, query: query, header: header}
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode %s %s body: %w", method, path, err)
		}
		r.body = bytes.NewReader(b)
		r.replay = func() io.Reader { return bytes.NewReader(b) }
		r.contentType = "application/json"
	}
	return c.do(ctx, r, out)
}

// A proxy's or page's HTML says nothing about what to change, so it is never passed
// on.
func (c *Client) decodeError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var er wire.ErrorResponse
	if json.Unmarshal(body, &er) == nil && er.Error.Code != "" {
		return &HTTPError{Status: resp.StatusCode, Err: er.Error}
	}
	status := strconv.Itoa(resp.StatusCode)
	if t := http.StatusText(resp.StatusCode); t != "" {
		status += " " + t
	}
	text := strings.TrimSpace(string(body))
	html := strings.Contains(resp.Header.Get("Content-Type"), "html") || strings.HasPrefix(text, "<")
	var msg string
	switch {
	case c.local:
		msg = "HTTP " + status + " from the admin socket"
	case html || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		msg = c.notKazari(status)
	default:
		msg = "HTTP " + status + " from " + c.base
		if line, _, _ := strings.Cut(text, "\n"); line != "" && len(line) <= 200 {
			msg += ": " + line
		}
	}
	return &HTTPError{Status: resp.StatusCode, Err: wire.Error{Code: "http_" + strconv.Itoa(resp.StatusCode), Message: msg}}
}

// notKazari explains a non-API answer and suggests the usual API host.
func (c *Client) notKazari(status string) string {
	msg := fmt.Sprintf("%s answered HTTP %s, which is not the Kazari API; it is usually https://%s.<base>", c.base, status, c.host)
	u, err := url.Parse(c.base)
	if err != nil || u.Host == "" {
		return msg
	}
	// Another host of the instance names the base; a page's host or the
	// apex cannot be told apart from here.
	first, rest, _ := strings.Cut(u.Host, ".")
	if first == c.host || rest == "" || (first != "api" && first != "mcp" && first != "admin") {
		return msg
	}
	u.Host = c.host + "." + rest
	return msg + "; try --url " + u.String()
}

// decodeSlice accepts a bare array or an object with one array field, independent of
// the server's envelope.
func decodeSlice[T any](c *Client, ctx context.Context, path string, query url.Values) ([]T, error) {
	var raw json.RawMessage
	if err := c.doJSON(ctx, http.MethodGet, path, query, nil, nil, &raw); err != nil {
		return nil, err
	}
	raw = bytes.TrimSpace(raw)
	var out []T
	if len(raw) > 0 && raw[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, fmt.Errorf("decode GET %s response: %w", path, err)
		}
		var found []json.RawMessage
		for _, v := range obj {
			if v = bytes.TrimSpace(v); len(v) > 0 && v[0] == '[' {
				found = append(found, v)
			}
		}
		if len(found) != 1 {
			return nil, fmt.Errorf("decode GET %s response: expected an array", path)
		}
		raw = found[0]
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode GET %s response: %w", path, err)
	}
	return out, nil
}

func seg(s string) string { return url.PathEscape(s) }

func filePath(p string) string {
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func ifMatch(version int) http.Header {
	if version <= 0 {
		return nil
	}
	return http.Header{"If-Match": {strconv.Quote(strconv.Itoa(version))}}
}

// Streams through a pipe so the bundle is never buffered; the transport closing the
// reader stops the writer.
func multipartBody(manifest any, bundle io.Reader) (io.ReadCloser, string) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		pw.CloseWithError(writeMultipart(mw, manifest, bundle))
	}()
	return pr, mw.FormDataContentType()
}

func writeMultipart(mw *multipart.Writer, manifest any, bundle io.Reader) error {
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="manifest"`)
	h.Set("Content-Type", "application/json")
	part, err := mw.CreatePart(h)
	if err != nil {
		return fmt.Errorf("manifest part: %w", err)
	}
	if err := json.NewEncoder(part).Encode(manifest); err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	h = textproto.MIMEHeader{}
	h.Set("Content-Disposition", `form-data; name="bundle"; filename="bundle.tar.gz"`)
	h.Set("Content-Type", "application/gzip")
	part, err = mw.CreatePart(h)
	if err != nil {
		return fmt.Errorf("bundle part: %w", err)
	}
	if _, err := io.Copy(part, bundle); err != nil {
		return fmt.Errorf("write bundle: %w", err)
	}
	return mw.Close()
}

type ListParams struct {
	Mine       string // created | updated | any
	Metadata   map[string]string
	Stale      string // include | exclude | only
	Deleted    string
	Search     string // text in the slug or the name
	Visibility string // public | unlisted | members | private | unpublished
	Owner      string // a handle; the admin list alone reads it
	Cursor     string
	Limit      int
}

func (p ListParams) values() url.Values {
	q := url.Values{}
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	set("mine", p.Mine)
	for k, v := range p.Metadata {
		q.Set("metadata."+k, v)
	}
	set("stale", p.Stale)
	set("deleted", p.Deleted)
	set("q", p.Search)
	set("visibility", p.Visibility)
	set("owner", p.Owner)
	set("cursor", p.Cursor)
	if p.Limit > 0 {
		q.Set("limit", strconv.Itoa(p.Limit))
	}
	return q
}

func (c *Client) Create(ctx context.Context, req artifact.CreateBody) (*artifact.PublishResult, error) {
	return call[artifact.PublishResult](ctx, c, http.MethodPost, "/artifacts", nil, nil, req)
}

func (c *Client) CreateBundle(ctx context.Context, manifest artifact.CreateManifest, bundle io.Reader) (*artifact.PublishResult, error) {
	body, ct := multipartBody(manifest, bundle)
	return send[artifact.PublishResult](ctx, c, request{method: http.MethodPost, path: "/artifacts", body: body, contentType: ct})
}

func (c *Client) Update(ctx context.Context, slug string, req artifact.UpdateBody) (*artifact.PublishResult, error) {
	return call[artifact.PublishResult](ctx, c, http.MethodPut, "/artifacts/"+seg(slug), nil, ifMatch(req.ExpectedVersion), req)
}

// A positive manifest.ExpectedVersion is also sent as If-Match.
func (c *Client) UpdateBundle(ctx context.Context, slug string, manifest artifact.UpdateBody, bundle io.Reader) (*artifact.PublishResult, error) {
	body, ct := multipartBody(manifest, bundle)
	return send[artifact.PublishResult](ctx, c, request{
		method:      http.MethodPut,
		path:        "/artifacts/" + seg(slug),
		body:        body,
		contentType: ct,
		header:      ifMatch(manifest.ExpectedVersion),
	})
}

func (c *Client) Patch(ctx context.Context, slug string, req artifact.UpdateBody) (*artifact.PublishResult, error) {
	return call[artifact.PublishResult](ctx, c, http.MethodPatch, "/artifacts/"+seg(slug), nil, nil, req)
}

func (c *Client) Get(ctx context.Context, slug string, files bool) (*artifact.Detail, error) {
	var q url.Values
	if files {
		q = url.Values{"files": {"true"}}
	}
	return call[artifact.Detail](ctx, c, http.MethodGet, "/artifacts/"+seg(slug), q, nil, nil)
}

const LatestVersion = -1

// version 0 means the published version, LatestVersion the latest.
func (c *Client) VersionFiles(ctx context.Context, slug string, version int) (*artifact.Detail, *artifact.VersionView, error) {
	get := func(before int) (*artifact.Detail, error) {
		q := url.Values{"files": {"true"}}
		if before > 0 {
			q.Set("files_before", strconv.Itoa(before))
		}
		return call[artifact.Detail](ctx, c, http.MethodGet, "/artifacts/"+seg(slug), q, nil, nil)
	}
	before := 0
	if version > 0 {
		before = version + 1
	}
	d, err := get(before)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case version == LatestVersion:
		version = d.Artifact.LatestVersion
	case version == 0:
		version = d.Artifact.PublishedVersion
		if d.NextFilesBefore != 0 && version < d.NextFilesBefore {
			if d, err = get(version + 1); err != nil {
				return nil, nil, err
			}
		}
	}
	for i := range d.Versions {
		if d.Versions[i].Number == version {
			return d, &d.Versions[i], nil
		}
	}
	return nil, nil, &HTTPError{Status: http.StatusNotFound, Err: wire.Error{
		Code:    errcode.VersionNotFound,
		Message: fmt.Sprintf("%s has no version %d; its latest is %d", slug, version, d.Artifact.LatestVersion),
	}}
}

func (c *Client) List(ctx context.Context, p ListParams) (*artifact.List, error) {
	return call[artifact.List](ctx, c, http.MethodGet, "/artifacts", p.values(), nil, nil)
}

func (c *Client) Publish(ctx context.Context, slug string, version int) (*artifact.PublishResult, error) {
	return call[artifact.PublishResult](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/publish", nil, nil, artifact.PublishBody{Version: version})
}

// DeleteVersion deletes one version that is neither published nor the latest.
func (c *Client) DeleteVersion(ctx context.Context, slug string, version int) (*artifact.DeletedVersions, error) {
	return call[artifact.DeletedVersions](ctx, c, http.MethodDelete, "/artifacts/"+seg(slug)+"/versions/"+strconv.Itoa(version), nil, nil, nil)
}

// Keeps the newest keep, the published one and newer staged ones; dryRun only lists.
func (c *Client) PruneVersions(ctx context.Context, slug string, keep int, dryRun bool) (*artifact.DeletedVersions, error) {
	return call[artifact.DeletedVersions](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/versions/prune", nil, nil, artifact.PruneBody{Keep: keep, DryRun: dryRun})
}

// grace is a Go duration; "" is the server default.
func (c *Client) MarkStale(ctx context.Context, slug, grace string) (*artifact.StaleResult, error) {
	return call[artifact.StaleResult](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/stale", nil, nil, artifact.StaleBody{Grace: grace})
}

func (c *Client) UnmarkStale(ctx context.Context, slug string) (*artifact.PublishResult, error) {
	return call[artifact.PublishResult](ctx, c, http.MethodDelete, "/artifacts/"+seg(slug)+"/stale", nil, nil, nil)
}

// The result's URL carries the token.
func (c *Client) CreateShareLink(ctx context.Context, slug string, req artifact.ShareLinkBody) (*artifact.CreatedShareLink, error) {
	return call[artifact.CreatedShareLink](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/share-links", nil, nil, req)
}

func (c *Client) ListShareLinks(ctx context.Context, slug string) (*artifact.ShareLinkList, error) {
	return call[artifact.ShareLinkList](ctx, c, http.MethodGet, "/artifacts/"+seg(slug)+"/share-links", nil, nil, nil)
}

func (c *Client) RevokeShareLink(ctx context.Context, slug, prefix string) error {
	return c.doJSON(ctx, http.MethodDelete, "/artifacts/"+seg(slug)+"/share-links/"+seg(prefix), nil, nil, nil, nil)
}

func (c *Client) SetVisibility(ctx context.Context, slug, visibility string) (*artifact.PublishResult, error) {
	return c.Patch(ctx, slug, artifact.UpdateBody{Visibility: &visibility})
}

// SetLocked locks the artifact to its owner and admins, or unlocks it.
func (c *Client) SetLocked(ctx context.Context, slug string, locked bool) (*artifact.PublishResult, error) {
	return c.Patch(ctx, slug, artifact.UpdateBody{Locked: &locked})
}

func (c *Client) Delete(ctx context.Context, slug string, hard bool) error {
	var q url.Values
	if hard {
		q = url.Values{"hard": {"true"}}
	}
	return c.doJSON(ctx, http.MethodDelete, "/artifacts/"+seg(slug), q, nil, nil, nil)
}

// Returns the Content-Type; the caller closes the body. version 0 is the published
// one; anchors prefix each text line for Edit's Start and End.
func (c *Client) ReadFile(ctx context.Context, slug, path string, version int, anchors bool) (io.ReadCloser, string, error) {
	q := url.Values{}
	if version > 0 {
		q.Set("version", strconv.Itoa(version))
	}
	if anchors {
		q.Set("anchors", "true")
	}
	resp, err := c.send(ctx, request{
		method: http.MethodGet,
		path:   "/artifacts/" + seg(slug) + "/files/" + filePath(path),
		query:  q,
	})
	if err != nil {
		return nil, "", err
	}
	return resp.Body, resp.Header.Get("Content-Type"), nil
}

// version 0 is the published one; returns the version it holds.
func (c *Client) Bundle(ctx context.Context, slug string, version int) (io.ReadCloser, int, error) {
	q := url.Values{}
	if version > 0 {
		q.Set("version", strconv.Itoa(version))
	}
	resp, err := c.send(ctx, request{method: http.MethodGet, path: "/artifacts/" + seg(slug) + "/bundle", query: q})
	if err != nil {
		return nil, 0, err
	}
	n, err := strconv.Atoi(resp.Header.Get(artifact.VersionHeader))
	if err != nil {
		resp.Body.Close()
		return nil, 0, fmt.Errorf("GET /artifacts/%s/bundle: the response names no version in %s", slug, artifact.VersionHeader)
	}
	return resp.Body, n, nil
}

// A positive ExpectedVersion fails with version_conflict if stale.
func (c *Client) Edit(ctx context.Context, slug string, req artifact.EditBody) (*artifact.EditResult, error) {
	return call[artifact.EditResult](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/edit", nil, ifMatch(req.ExpectedVersion), req)
}

func (c *Client) Skill(ctx context.Context) (string, error) {
	resp, err := c.send(ctx, request{method: http.MethodGet, path: "/skill"})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("read GET /skill response: %w", err)
	}
	return string(b), nil
}

func (c *Client) Me(ctx context.Context) (*user.Me, error) {
	return call[user.Me](ctx, c, http.MethodGet, "/me", nil, nil, nil)
}

// Needs no credential: the OIDC token is one.
func (c *Client) CIKey(ctx context.Context, token string) (*user.IssuedKey, error) {
	return call[user.IssuedKey](ctx, c, http.MethodPost, "/ci/key", nil, nil, publisher.CIKeyBody{Token: token})
}

// Never includes secrets.
func (c *Client) MyKeys(ctx context.Context) ([]user.APIKeyView, error) {
	return decodeSlice[user.APIKeyView](c, ctx, "/me/keys", nil)
}

// Bounded by the key the client holds. The secret is in the result exactly once.
func (c *Client) IssueMyKey(ctx context.Context, req user.IssueKeyBody) (*user.IssuedKey, error) {
	return call[user.IssuedKey](ctx, c, http.MethodPost, "/me/keys", nil, nil, req)
}

func (c *Client) RevokeMyKey(ctx context.Context, prefix string) error {
	return c.doJSON(ctx, http.MethodDelete, "/me/keys/"+seg(prefix), nil, nil, nil, nil)
}

// The old key works until overlap passes; "" is the server default.
func (c *Client) RotateMyKey(ctx context.Context, prefix, overlap string) (*user.IssuedKey, error) {
	return call[user.IssuedKey](ctx, c, http.MethodPost, "/me/keys/"+seg(prefix)+"/rotate", nil, nil, user.RotateKeyBody{Overlap: overlap})
}
