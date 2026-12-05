package apiclient

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/PeterBooker/kazari/internal/api"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/publisher"
	"github.com/PeterBooker/kazari/internal/scheduler"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
	"github.com/PeterBooker/kazari/internal/wire"
)

// These methods need an admin-host Client with the admin token or an admin-role key.

func (c *Client) ListUsers(ctx context.Context) ([]user.View, error) {
	return decodeSlice[user.View](c, ctx, "/users", nil)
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

func (c *Client) TransferAll(ctx context.Context, handle, owner string) (*api.TransferredArtifacts, error) {
	return call[api.TransferredArtifacts](ctx, c, http.MethodPost, "/users/"+seg(handle)+"/transfer", nil, nil, api.TransferRequest{Owner: owner})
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

// The caller closes the stream. certs is granted on the admin socket alone.
func (c *Client) Backup(ctx context.Context, certs bool) (io.ReadCloser, error) {
	var q url.Values
	if certs {
		q = url.Values{"certs": {"true"}}
	}
	resp, err := c.send(ctx, request{method: http.MethodPost, path: "/backup", query: q})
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

func (c *Client) AdminListArtifacts(ctx context.Context, p ListParams) (*api.ArtifactList, error) {
	return call[api.ArtifactList](ctx, c, http.MethodGet, "/artifacts", p.values(), nil, nil)
}

func (c *Client) Transfer(ctx context.Context, slug, owner string) (*api.Artifact, error) {
	return call[api.Artifact](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/transfer", nil, nil, api.TransferRequest{Owner: owner})
}

func (c *Client) Hide(ctx context.Context, slug string) (*api.Artifact, error) {
	return call[api.Artifact](ctx, c, http.MethodPost, "/artifacts/"+seg(slug)+"/hide", nil, nil, nil)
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

// days counts today.
func (c *Client) ViewSummary(ctx context.Context, days int) (*views.SummaryView, error) {
	return call[views.SummaryView](ctx, c, http.MethodGet, "/views", viewQuery(days), nil, nil)
}

func (c *Client) ArtifactViews(ctx context.Context, slug string, days int) (*views.ReportView, error) {
	return call[views.ReportView](ctx, c, http.MethodGet, "/artifacts/"+seg(slug)+"/views", viewQuery(days), nil, nil)
}

func viewQuery(days int) url.Values {
	q := url.Values{}
	if days > 0 {
		q.Set("days", strconv.Itoa(days))
	}
	return q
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
