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

// RequireLock refuses a lock or unlock from a principal without artifacts:share: a lock decides who can
// change an artifact, as a visibility decides who can open it.
func RequireLock(p auth.Principal, locked *bool) error {
	if locked == nil || p.HasScope(auth.ScopeShare) {
		return nil
	}
	return Errorf(ErrForbidden, "scope %q required to lock or unlock an artifact", auth.ScopeShare)
}

// RequireShare refuses a visibility from a principal without artifacts:share, which covers who can open an artifact.
func RequireShare(p auth.Principal, visibility string) error {
	if visibility == "" || p.HasScope(auth.ScopeShare) {
		return nil
	}
	return Errorf(ErrForbidden,
		"scope %q required to set visibility: this credential cannot choose who opens a page; without visibility the "+
			"artifact keeps its own, and a new one gets the instance default, so check with the person who asked first",
		auth.ScopeShare)
}
