// Package audit records who did what to which artifact.
package audit

import (
	"context"
	"fmt"
	"time"

	"github.com/PeterBooker/kazari/internal/errcode"
)

const (
	ArtifactCreate  = "artifact.create"
	ArtifactImport  = "artifact.import"
	ArtifactUpdate  = "artifact.update"
	ArtifactPublish = "artifact.publish"
	// Details["versions"] lists the numbers deleted, comma-separated.
	ArtifactVersionDelete = "artifact.version_delete"
	ArtifactStale         = "artifact.stale"
	ArtifactUnstale       = "artifact.unstale"
	ArtifactVisibility    = "artifact.visibility"
	ArtifactLock          = "artifact.lock" // Details["locked"] is "true" or "false"
	ArtifactDelete        = "artifact.delete"
	ArtifactRestore       = "artifact.restore"
	ArtifactPurge         = "artifact.purge"
	ArtifactFree          = "artifact.free" // tombstone removed
	ArtifactTransfer      = "artifact.transfer"
	ShareLinkCreate       = "share_link.create"
	ShareLinkRevoke       = "share_link.revoke"
	// A comment or a thread of a review: Details["thread"] is the thread's
	// number, and for a guest Details["link"] the prefix of their share
	// link. A comment's text is never recorded.
	CommentCreate = "comment.create"
	CommentDelete = "comment.delete"
	ThreadResolve = "thread.resolve"
	ThreadReopen  = "thread.reopen"
	UserCreate    = "user.create"
	UserUpdate    = "user.update"
	KeyIssue      = "key.issue"
	KeyRevoke     = "key.revoke"
	KeyRotate     = "key.rotate"
	// A trusted publisher added or removed: Details name its issuer,
	// repository and slugs.
	PublisherCreate = "publisher.create"
	PublisherDelete = "publisher.delete"
	// A job of a trusted publisher got a key: Details name the publisher's
	// id, the repository, the run, the ref and the key's prefix.
	PublisherKey = "publisher.key"
	// A link that sets a password: Details["purpose"] is invite, reset or
	// setup.
	InviteCreate    = "invite.create"
	InviteUse       = "invite.use"
	InviteRevoke    = "invite.revoke"
	PasswordSet     = "password.set"
	RecoveryCreate  = "recovery.create"
	RecoveryUse     = "recovery.use"
	PasskeyCreate   = "passkey.create"
	PasskeyDelete   = "passkey.delete"
	SessionRevoke   = "session.revoke" // a person's browser sessions ended
	DashboardSignIn = "dashboard.signin"
	AuditExport     = "audit.export"
	BackupCreate    = "backup.create"
)

type Event struct {
	ID     int64
	At     time.Time
	Actor  string // handle, or "scheduler" / "admin"
	Action string
	Slug   string
	// Subject is the handle of the person whose account the event changed
	// or signed in to, whoever acted; "" for an event about no account.
	Subject string
	Details map[string]string
}

// Recorder appends events. Rows are written after the store call they
// describe, outside its transaction, so a crash in between loses one row.
// The event has happened: Record writes it even when ctx has ended.
type Recorder interface {
	Record(ctx context.Context, e Event) error
}

// Query filters a listing. Every set field must match.
type Query struct {
	Since   time.Time // inclusive
	Until   time.Time // exclusive
	Slug    string
	Actor   string
	Subject string
	// Actions keeps the events whose action is one of these. An entry
	// ending in "." is a prefix: "artifact." matches every artifact action.
	Actions []string
	// Cursor is the NextCursor of the page before; it continues that
	// listing when the other fields are the same.
	Cursor string
	Limit  int // 0 = 100, capped at 1000
}

const MaxActions = 32

// ErrInvalidQuery is a Query no listing can answer: a cursor that is not
// one, an empty action or more than MaxActions of them.
var ErrInvalidQuery = errcode.Text(errcode.InvalidArgument, "audit: invalid query")

// Validate checks the Actions of q; the cursor is checked where it is decoded.
func (q Query) Validate() error {
	if len(q.Actions) > MaxActions {
		return fmt.Errorf("%w: at most %d actions", ErrInvalidQuery, MaxActions)
	}
	for _, a := range q.Actions {
		if a == "" || a == "." {
			return fmt.Errorf("%w: an action is empty", ErrInvalidQuery)
		}
	}
	return nil
}

type Page struct {
	Events     []Event
	NextCursor string // empty on the last page
}

// PageView is a page as the admin API returns it.
type PageView struct {
	Events     []EventView `json:"events"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

type EventView struct {
	At      time.Time         `json:"at"`
	Actor   string            `json:"actor"`
	Action  string            `json:"action"`
	Slug    string            `json:"slug,omitempty"`
	Subject string            `json:"subject,omitempty"`
	Details map[string]string `json:"details,omitempty"`
}

func (p Page) View() PageView {
	out := PageView{Events: make([]EventView, 0, len(p.Events)), NextCursor: p.NextCursor}
	for _, e := range p.Events {
		out.Events = append(out.Events, e.View())
	}
	return out
}

func (e Event) View() EventView {
	return EventView{At: e.At, Actor: e.Actor, Action: e.Action, Slug: e.Slug, Subject: e.Subject, Details: e.Details}
}

type Reader interface {
	List(ctx context.Context, q Query) (Page, error)
}

type Nop struct{}

func (Nop) Record(context.Context, Event) error { return nil }

type Memory struct{ Events []Event }

func (m *Memory) Record(_ context.Context, e Event) error {
	m.Events = append(m.Events, e)
	return nil
}
