package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/present"
	"github.com/PeterBooker/kazari/internal/review"
)

// The Events extension, in poll mode: a client asks what happened on the
// comments since a cursor, and the server keeps nothing between two polls.
const (
	eventsExtension = "io.modelcontextprotocol/events"
	// eventsRevision is the first protocol revision the extension is
	// defined for.
	eventsRevision = "2026-07-28"
	// EventsPollInterval is how long a client is asked to wait between two
	// polls that found nothing more.
	EventsPollInterval = 30 * time.Second

	eventCommentCreated = "comment.created"
	eventThreadResolved = "thread.resolved"
	eventThreadReopened = "thread.reopened"
)

// The extension's error codes.
const (
	codeEventNotFound  = -32023
	codeEventForbidden = -32024
)

// eventKinds are the event types and the kind of row each one reports.
var eventKinds = map[string]string{
	eventCommentCreated: review.KindComment,
	eventThreadResolved: review.KindResolve,
	eventThreadReopened: review.KindReopen,
}

type eventType struct {
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	Delivery      []string       `json:"delivery"`
	InputSchema   map[string]any `json:"inputSchema"`
	PayloadSchema map[string]any `json:"payloadSchema"`
}

type eventsListParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

type eventsListResult struct {
	mcp.ResultBase
	ResultType string      `json:"resultType,omitempty"`
	Events     []eventType `json:"events"`
}

type eventsPollParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// Cursor is nil to start from now.
	Cursor    *string `json:"cursor,omitempty"`
	MaxAgeMs  *int64  `json:"maxAgeMs,omitempty"`
	MaxEvents *int    `json:"maxEvents,omitempty"`
}

type eventArguments struct {
	Slug string `json:"slug,omitempty"`
}

// eventData says where to look, and never what was written: the words of a
// comment are read with list_comments, which frames them as data.
type eventData struct {
	Slug       string `json:"slug"`
	Thread     int    `json:"thread"`
	CommentID  int64  `json:"comment_id"`
	Version    int    `json:"version"`
	AuthorKind string `json:"author_kind"`
}

type eventOccurrence struct {
	EventID   string    `json:"eventId"`
	Name      string    `json:"name"`
	Timestamp string    `json:"timestamp"`
	Data      eventData `json:"data"`
}

type eventsPollResult struct {
	mcp.ResultBase
	ResultType string            `json:"resultType,omitempty"`
	Events     []eventOccurrence `json:"events"`
	Cursor     string            `json:"cursor"`
	Truncated  bool              `json:"truncated"`
	HasMore    bool              `json:"hasMore"`
	NextPollMs int               `json:"nextPollMs"`
}

func eventTypes() []eventType {
	input := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug": map[string]any{"type": "string", "description": "Keep the events of this artifact. Without it, the events of " +
				"the artifacts the credential's user owns, created or updated."},
		},
		"additionalProperties": false,
	}
	payload := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"slug":        map[string]any{"type": "string", "description": "The artifact."},
			"thread":      map[string]any{"type": "integer", "description": "The thread's number, for list_comments with thread."},
			"comment_id":  map[string]any{"type": "integer"},
			"version":     map[string]any{"type": "integer", "description": "The version the thread was written on."},
			"author_kind": map[string]any{"type": "string", "enum": []string{review.AuthorMember, review.AuthorGuest, review.AuthorAgent}},
		},
		"required": []string{"slug", "thread", "comment_id", "version", "author_kind"},
	}
	describe := func(name, what string) eventType {
		return eventType{Name: name, Delivery: []string{"poll"}, InputSchema: input, PayloadSchema: payload,
			Description: what + " The event names the thread and holds no text: read it with list_comments."}
	}
	return []eventType{
		describe(eventCommentCreated, "Someone commented on an artifact: a new thread, or a reply."),
		describe(eventThreadResolved, "A thread of comments was resolved."),
		describe(eventThreadReopened, "A resolved thread of comments was opened again."),
	}
}

// offersEvents reports whether p is offered the extension: on an instance
// that keeps comments, to a credential that may read them.
func (b *builder) offersEvents(p auth.Principal) bool {
	return b.o.Review && b.d.Review != nil && p.HasScope(auth.ScopeReview)
}

func (b *builder) addEvents(s *mcp.Server, p auth.Principal) {
	types := eventTypes()
	actor := present.ReviewActor(p, true)
	must(mcp.AddReceivingCustomMethod(s, "events/list",
		func(context.Context, *mcp.ServerSession, *eventsListParams) (*eventsListResult, error) {
			return &eventsListResult{ResultType: "complete", Events: types}, nil
		}))
	must(mcp.AddReceivingCustomMethod(s, "events/poll",
		func(ctx context.Context, _ *mcp.ServerSession, params *eventsPollParams) (*eventsPollResult, error) {
			if params == nil {
				params = &eventsPollParams{}
			}
			kind, ok := eventKinds[params.Name]
			if !ok {
				return nil, &jsonrpc.Error{Code: codeEventNotFound, Data: json.RawMessage(`{"kind":"event"}`),
					Message: "no event named " + strconv.Quote(params.Name) + "; events/list names the events of this server"}
			}
			req := review.EventsRequest{Kind: kind}
			if len(bytes.TrimSpace(params.Arguments)) > 0 {
				var args eventArguments
				dec := json.NewDecoder(bytes.NewReader(params.Arguments))
				dec.DisallowUnknownFields()
				if err := dec.Decode(&args); err != nil {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "arguments takes slug alone, a string"}
				}
				req.Slug = args.Slug
			}
			if params.Cursor != nil {
				if *params.Cursor == "" {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "cursor is the cursor of an earlier poll, or null to start from now"}
				}
				req.Cursor = *params.Cursor
			}
			if params.MaxAgeMs != nil {
				if *params.MaxAgeMs < 0 {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "maxAgeMs is not negative"}
				}
				req.MaxAge = time.Duration(min(*params.MaxAgeMs, int64(maxEventAge/time.Millisecond))) * time.Millisecond
			}
			if params.MaxEvents != nil {
				if *params.MaxEvents < 1 {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "maxEvents is at least 1"}
				}
				req.Limit = *params.MaxEvents
			}
			got, err := b.d.Review.Events(ctx, actor, req)
			if err != nil {
				return nil, eventError(err)
			}
			out := &eventsPollResult{ResultType: "complete", Events: make([]eventOccurrence, 0, len(got.Rows)), Cursor: got.Cursor,
				Truncated: got.Skipped, HasMore: got.More, NextPollMs: int(EventsPollInterval / time.Millisecond)}
			for _, a := range got.Rows {
				out.Events = append(out.Events, eventOccurrence{
					EventID: strconv.FormatInt(a.ID, 10), Name: params.Name, Timestamp: a.CreatedAt.UTC().Format(time.RFC3339),
					Data: eventData{Slug: a.Slug, Thread: a.Thread, CommentID: a.ID, Version: a.Version, AuthorKind: a.AuthorKind},
				})
			}
			return out, nil
		}))
}

// maxEventAge bounds maxAgeMs so that it fits a duration.
const maxEventAge = 10 * 365 * 24 * time.Hour

// eventError is the extension's error for a refusal of the comments: a bad
// request is the caller's to fix, and an artifact the credential may not
// read is not theirs to listen to.
func eventError(err error) error {
	_, body := present.Error(err)
	switch {
	case errors.Is(err, review.ErrInvalid), errors.Is(err, artifact.ErrInvalidArgument):
		return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: body.Message}
	case errors.Is(err, artifact.ErrNotFound), errors.Is(err, artifact.ErrGone), errors.Is(err, artifact.ErrForbidden),
		errors.Is(err, review.ErrForbidden), errors.Is(err, review.ErrDisabled):
		return &jsonrpc.Error{Code: codeEventForbidden, Message: body.Message}
	}
	return err
}

// checkEventName holds events/poll to the rule of the transport's routing
// headers that the SDK applies to its own methods: Mcp-Name carries the
// event's name, and a request where the two differ is refused.
func (b *builder) checkEventName(next http.Handler) http.Handler {
	limit := b.bodyLimit()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Body == nil || r.Header.Get("Mcp-Method") != "events/poll" ||
			r.Header.Get("Mcp-Protocol-Version") < eventsRevision {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}
		r.Body = struct {
			io.Reader
			io.Closer
		}{bytes.NewReader(body), r.Body}
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		// A body the SDK will refuse is left to it.
		if json.Unmarshal(body, &msg) != nil || msg.Method != "events/poll" || r.Header.Get("Mcp-Name") == msg.Params.Name {
			next.ServeHTTP(w, r)
			return
		}
		if len(msg.ID) == 0 {
			msg.ID = json.RawMessage("null")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{
			"code": mcp.CodeHeaderMismatch, "message": "header mismatch: the Mcp-Name header does not carry the event name of the request",
		}})
	})
}
