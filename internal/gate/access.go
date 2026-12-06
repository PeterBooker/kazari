package gate

// Via is how a request was let in to a page.
type Via string

const (
	ViaPublic    Via = "public"
	ViaMember    Via = "member"
	ViaShareLink Via = "share_link"
	// ViaKey is an API key in the request: a tool, never a view.
	ViaKey Via = "key"
)

// Handle is the member's, or the key owner's for ViaKey. Link is the share link's prefix, with its label
// and whether it carries the right to comment. NoReview marks a member who signed in with an API key
// lacking artifacts:review.
type Access struct {
	Via        Via
	Handle     string
	Link       string
	LinkLabel  string
	MayComment bool
	NoReview   bool
}
