package oauth

import "time"

// Grant is a client's connection for a user, as the admin API lists it. ID is the
// number in the "oauth:<id>" credential of the audit log and stays the same across
// refreshes. CreatedAt is the last refresh, ExpiresAt when the grant lapses
// unless it is refreshed again, and KeyPrefix the API key it was approved
// with, whose scopes, restriction and expiry it shares.
type Grant struct {
	ID        int64      `json:"id"`
	ClientID  string     `json:"client_id"`
	Client    string     `json:"client,omitempty"`
	User      string     `json:"user"`
	Scopes    []string   `json:"scopes"`
	KeyPrefix string     `json:"key_prefix,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// View is the grant of t, a refresh token of the family, whose client is named client.
func (t Token) View(client string) Grant {
	return Grant{ID: t.FamilyID, ClientID: t.ClientID, Client: client, User: t.UserHandle, Scopes: t.Scopes,
		KeyPrefix: t.KeyPrefix, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, RevokedAt: t.RevokedAt}
}
