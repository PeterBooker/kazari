package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/wire"
)

// These methods need an admin-host Client with the admin token or an admin-role key.

// ListUsers reads every page.
func (c *Client) ListUsers(ctx context.Context) ([]user.View, error) {
	var (
		out    []user.View
		cursor string
	)
	for {
		q := url.Values{"limit": {strconv.Itoa(user.MaxPageSize)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var raw json.RawMessage
		if err := c.doJSON(ctx, http.MethodGet, "/users", q, nil, nil, &raw); err != nil {
			return nil, err
		}
		// A server from before the list had pages answers with everyone, as an array.
		if raw = bytes.TrimSpace(raw); len(raw) > 0 && raw[0] == '[' {
			if err := json.Unmarshal(raw, &out); err != nil {
				return nil, fmt.Errorf("decode GET /users response: %w", err)
			}
			return out, nil
		}
		var page user.PageView
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, fmt.Errorf("decode GET /users response: %w", err)
		}
		out = append(out, page.Users...)
		if page.NextCursor == "" || len(page.Users) == 0 {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

func (c *Client) CreateUser(ctx context.Context, req user.CreateBody) (*user.View, error) {
	return call[user.View](ctx, c, http.MethodPost, "/users", nil, nil, req)
}

func (c *Client) UpdateUser(ctx context.Context, handle string, req user.UpdateBody) (*user.View, error) {
	return call[user.View](ctx, c, http.MethodPatch, "/users/"+seg(handle), nil, nil, req)
}

func (c *Client) GetUser(ctx context.Context, handle string) (*user.View, error) {
	return call[user.View](ctx, c, http.MethodGet, "/users/"+seg(handle), nil, nil, nil)
}

// Moves the pair from any other user it was linked to.
func (c *Client) LinkIdentity(ctx context.Context, handle string, req user.IdentityBody) error {
	return c.doJSON(ctx, http.MethodPost, "/users/"+seg(handle)+"/identities", nil, nil, req, nil)
}

func (c *Client) UnlinkIdentity(ctx context.Context, handle, issuer, subject string) error {
	req := user.IdentityBody{Issuer: issuer, Subject: subject}
	return c.doJSON(ctx, http.MethodPost, "/users/"+seg(handle)+"/identities/unlink", nil, nil, req, nil)
}

func (c *Client) TransferAll(ctx context.Context, handle, owner string) (*artifact.Transferred, error) {
	return call[artifact.Transferred](ctx, c, http.MethodPost, "/users/"+seg(handle)+"/transfer", nil, nil, artifact.TransferBody{Owner: owner})
}

// The link's address is in the result exactly once.
func (c *Client) Invite(ctx context.Context, req user.InviteBody) (*user.Invited, error) {
	return call[user.Invited](ctx, c, http.MethodPost, "/invites", nil, nil, req)
}

// Ends the previous link.
func (c *Client) IssueLink(ctx context.Context, handle string, req user.LinkBody) (*user.CreatedLink, error) {
	return call[user.CreatedLink](ctx, c, http.MethodPost, "/users/"+seg(handle)+"/links", nil, nil, req)
}

func (c *Client) SetupLink(ctx context.Context) (*user.CreatedLink, error) {
	return call[user.CreatedLink](ctx, c, http.MethodPost, "/setup-link", nil, nil, nil)
}

func (c *Client) ListLinks(ctx context.Context) ([]user.LinkView, error) {
	return decodeSlice[user.LinkView](c, ctx, "/invites", nil)
}

func (c *Client) RevokeLink(ctx context.Context, id int64) error {
	return c.doJSON(ctx, http.MethodDelete, "/invites/"+strconv.FormatInt(id, 10), nil, nil, nil, nil)
}

func (c *Client) ListPublishers(ctx context.Context) ([]publisher.View, error) {
	return decodeSlice[publisher.View](c, ctx, "/publishers", nil)
}

func (c *Client) AddPublisher(ctx context.Context, req publisher.AddBody) (*publisher.View, error) {
	return call[publisher.View](ctx, c, http.MethodPost, "/publishers", nil, nil, req)
}

func (c *Client) RemovePublisher(ctx context.Context, id int64) error {
	return c.doJSON(ctx, http.MethodDelete, "/publishers/"+strconv.FormatInt(id, 10), nil, nil, nil, nil)
}

func (c *Client) EndSessions(ctx context.Context, handle string) error {
	return c.doJSON(ctx, http.MethodDelete, "/users/"+seg(handle)+"/sessions", nil, nil, nil, nil)
}

// The caller closes the stream. certs is granted on the admin socket alone. held
// lists the blobs the caller has, one hash a line, which the archive then leaves
// out; nil asks for every blob.
func (c *Client) Backup(ctx context.Context, certs bool, held io.Reader) (io.ReadCloser, error) {
	var q url.Values
	if certs {
		q = url.Values{"certs": {"true"}}
	}
	req := request{method: http.MethodPost, path: "/backup", query: q}
	if held != nil {
		req.body, req.contentType = held, "text/plain"
	}
	resp, err := c.send(ctx, req)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

func (c *Client) ListKeys(ctx context.Context, handle string) ([]user.APIKeyView, error) {
	return decodeSlice[user.APIKeyView](c, ctx, "/users/"+seg(handle)+"/keys", nil)
}

// The secret is in the result exactly once.
func (c *Client) IssueKey(ctx context.Context, handle string, req user.IssueKeyBody) (*user.IssuedKey, error) {
	return call[user.IssuedKey](ctx, c, http.MethodPost, "/users/"+seg(handle)+"/keys", nil, nil, req)
}

func (c *Client) RevokeKey(ctx context.Context, handle, prefix string) error {
	return c.doJSON(ctx, http.MethodDelete, "/users/"+seg(handle)+"/keys/"+seg(prefix), nil, nil, nil, nil)
}

// The old key works until overlap passes; "" is the server default.
func (c *Client) RotateKey(ctx context.Context, handle, prefix, overlap string) (*user.IssuedKey, error) {
	path := "/users/" + seg(handle) + "/keys/" + seg(prefix) + "/rotate"
	return call[user.IssuedKey](ctx, c, http.MethodPost, path, nil, nil, user.RotateKeyBody{Overlap: overlap})
}

func (c *Client) ListGrants(ctx context.Context, handle string) ([]oauth.Grant, error) {
	return decodeSlice[oauth.Grant](c, ctx, "/users/"+seg(handle)+"/grants", nil)
}

func (c *Client) RevokeGrant(ctx context.Context, id int64) error {
	return c.doJSON(ctx, http.MethodDelete, "/grants/"+strconv.FormatInt(id, 10), nil, nil, nil, nil)
}

func (c *Client) AdminListArtifacts(ctx context.Context, p ListParams) (*artifact.List, error) {
	return call[artifact.List](ctx, c, http.MethodGet, "/artifacts", p.values(), nil, nil)
}

func (c *Client) Transfer(ctx context.Context, slug, owner string) (*artifact.View, error) {
	return call[artifact.View](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/transfer", nil, nil, artifact.TransferBody{Owner: owner})
}

func (c *Client) Hide(ctx context.Context, slug string) (*artifact.View, error) {
	return call[artifact.View](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/hide", nil, nil, nil)
}

func (c *Client) Settings(ctx context.Context) (map[string]any, error) {
	out, err := call[map[string]any](ctx, c, http.MethodGet, "/settings", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	return *out, nil
}

// Maps each non-default setting to its origin, such as "KAZARI_LISTEN_HTTP in the
// environment".
func (c *Client) SettingSources(ctx context.Context) (map[string]string, error) {
	out, err := call[map[string]string](ctx, c, http.MethodGet, "/settings/sources", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	return *out, nil
}

func (c *Client) Jobs(ctx context.Context) ([]scheduler.JobStatusView, error) {
	return decodeSlice[scheduler.JobStatusView](c, ctx, "/jobs", nil)
}

func (c *Client) RunJob(ctx context.Context, name string) error {
	return c.doJSON(ctx, http.MethodPost, "/jobs/"+seg(name)+"/run", nil, nil, nil, nil)
}

type AuditParams struct {
	Since, Until string // RFC 3339; Since is inclusive, Until is not
	Slug         string
	Actor        string
	Subject      string
	// A trailing "." makes an action a prefix, such as "artifact.".
	Actions []string
	Cursor  string
	Limit   int
}

func (p AuditParams) values() url.Values {
	q := url.Values{}
	set := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	set("since", p.Since)
	set("until", p.Until)
	set("slug", p.Slug)
	set("actor", p.Actor)
	set("subject", p.Subject)
	for _, a := range p.Actions {
		q.Add("action", a)
	}
	set("cursor", p.Cursor)
	if p.Limit > 0 {
		q.Set("limit", strconv.Itoa(p.Limit))
	}
	return q
}

func (c *Client) Audit(ctx context.Context, p AuditParams) (*audit.PageView, error) {
	return call[audit.PageView](ctx, c, http.MethodGet, "/audit", p.values(), nil, nil)
}

func (c *Client) Health(ctx context.Context) (*wire.Health, error) {
	return call[wire.Health](ctx, c, http.MethodGet, "/health", nil, nil, nil)
}
