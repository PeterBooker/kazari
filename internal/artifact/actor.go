package artifact

import (
	"strings"

	"github.com/PeterBooker/kazari/internal/auth"
)

// ActorOf is the actor a request's principal acts as.
func ActorOf(p auth.Principal) Actor {
	return Actor{Handle: p.Handle, Admin: p.Admin, QuotaBytes: p.QuotaBytes, Credential: credential(p),
		CanDelete: p.HasScope(auth.ScopeDelete), Slugs: p.Slugs,
		Operator: p.Source == auth.SourceAdminToken || p.Source == auth.SourceLocal}
}

// credential reads "api_key:<prefix>", "oauth:<id>", or the source alone without a key id.
func credential(p auth.Principal) string {
	switch {
	case p.Source == "":
		return p.KeyID
	case p.KeyID == "":
		return p.Source
	case strings.HasPrefix(p.KeyID, p.Source+":"):
		return p.KeyID
	}
	return p.Source + ":" + p.KeyID
}
