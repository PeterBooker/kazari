package publisher

import "time"

// View is a publisher as the admin API returns it: a repository whose CI jobs get keys
// in exchange for the OIDC token their CI issues them. Ref and Environment, when set,
// are the ref and the environment a job must run in. TTL is how long such a key
// lasts, as a duration.
type View struct {
	ID           int64      `json:"id"`
	Issuer       string     `json:"issuer"`
	Repository   string     `json:"repository"`
	RepositoryID string     `json:"repository_id,omitempty"`
	Handle       string     `json:"handle"`
	Ref          string     `json:"ref,omitempty"`
	Environment  string     `json:"environment,omitempty"`
	Slugs        []string   `json:"slugs"`
	Scopes       []string   `json:"scopes"`
	TTL          string     `json:"ttl"`
	CreatedBy    string     `json:"created_by,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
}

// AddBody is POST /publishers on the admin API. Issuer is
// "github", "gitlab" or an https address; Ref a full ref, or the start of one
// ending in *; TTL a duration such as 30m.
type AddBody struct {
	Issuer      string   `json:"issuer"`
	Repository  string   `json:"repository"`
	Ref         string   `json:"ref,omitempty"`         // default: any ref
	Environment string   `json:"environment,omitempty"` // default: any environment or none
	Handle      string   `json:"handle"`
	Slugs       []string `json:"slugs"`
	Scopes      []string `json:"scopes,omitempty"` // default: read, write
	TTL         string   `json:"ttl,omitempty"`    // default: 1h
}

// CIKeyBody is POST /ci/key: the OIDC token a CI issued the job, with the
// API's address as its audience.
type CIKeyBody struct {
	Token string `json:"token"`
}

func (p *Publisher) View() View {
	return View{
		ID: p.ID, Issuer: p.Issuer, Repository: p.Repository, RepositoryID: p.RepositoryID, Handle: p.Handle,
		Ref: p.Ref, Environment: p.Environment, Slugs: p.Slugs, Scopes: p.Scopes, TTL: FormatTTL(p.TTL), CreatedBy: p.CreatedBy, CreatedAt: p.CreatedAt,
		LastUsedAt: p.LastUsedAt,
	}
}
