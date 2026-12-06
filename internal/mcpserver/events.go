package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/mcpx"
)

// The Events extension in poll mode: clients ask what happened since a cursor; the
// server keeps nothing between polls. The events are those features registered.
const (
	eventsExtension = "io.modelcontextprotocol/events"
	// eventsRevision is the first protocol revision defining the extension.
	eventsRevision = "2026-07-28"
	// EventsPollInterval is the wait asked between polls that found nothing.
	EventsPollInterval = 30 * time.Second
)

type eventsListParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}

type eventsListResult struct {
	mcp.ResultBase
	ResultType string           `json:"resultType,omitempty"`
	Events     []mcpx.EventType `json:"events"`
}

type eventsPollParams struct {
	mcp.ParamsBase
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Cursor    *string         `json:"cursor,omitempty"`
	MaxAgeMs  *int64          `json:"maxAgeMs,omitempty"`
	MaxEvents *int            `json:"maxEvents,omitempty"`
}

type eventsPollResult struct {
	mcp.ResultBase
	ResultType string            `json:"resultType,omitempty"`
	Events     []mcpx.Occurrence `json:"events"`
	Cursor     string            `json:"cursor"`
	Truncated  bool              `json:"truncated"`
	HasMore    bool              `json:"hasMore"`
	NextPollMs int               `json:"nextPollMs"`
}

// events are the registered events p may hear.
func (b *builder) events(p auth.Principal) []mcpx.Events {
	var out []mcpx.Events
	for _, e := range b.d.Tools.Events() {
		if p.HasScope(e.Scope) {
			out = append(out, e)
		}
	}
	return out
}

func (b *builder) offersEvents(p auth.Principal) bool { return len(b.events(p)) > 0 }

func (b *builder) addEvents(s *mcp.Server, p auth.Principal) {
	var types []mcpx.EventType
	byName := map[string]mcpx.Events{}
	for _, e := range b.events(p) {
		types = append(types, e.Types...)
		for _, t := range e.Types {
			byName[t.Name] = e
		}
	}
	must(mcp.AddReceivingCustomMethod(s, "events/list",
		func(context.Context, *mcp.ServerSession, *eventsListParams) (*eventsListResult, error) {
			return &eventsListResult{ResultType: "complete", Events: types}, nil
		}))
	must(mcp.AddReceivingCustomMethod(s, "events/poll",
		func(ctx context.Context, _ *mcp.ServerSession, params *eventsPollParams) (*eventsPollResult, error) {
			if params == nil {
				params = &eventsPollParams{}
			}
			source, ok := byName[params.Name]
			if !ok {
				return nil, &jsonrpc.Error{Code: mcpx.CodeEventNotFound, Data: json.RawMessage(`{"kind":"event"}`),
					Message: "no event named " + strconv.Quote(params.Name) + "; events/list names the events of this server"}
			}
			req := mcpx.Poll{Name: params.Name}
			if len(bytes.TrimSpace(params.Arguments)) > 0 {
				args, err := source.Arguments(params.Arguments)
				if err != nil {
					return nil, err
				}
				req.Arguments = args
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
			got, err := source.Poll(ctx, p, req)
			if err != nil {
				return nil, err
			}
			return &eventsPollResult{ResultType: "complete", Events: got.Events, Cursor: got.Cursor, Truncated: got.Truncated,
				HasMore: got.HasMore, NextPollMs: int(EventsPollInterval / time.Millisecond)}, nil
		}))
}

// maxEventAge keeps maxAgeMs within a duration.
const maxEventAge = 10 * 365 * 24 * time.Hour

// checkEventName applies the SDK's routing-header rule to events/poll: Mcp-Name must
// equal the event's name.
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
		if json.Unmarshal(body, &msg) != nil || msg.Method != "events/poll" {
			next.ServeHTTP(w, r)
			return
		}
		message := "header mismatch: the Mcp-Name header does not carry the event name of the request"
		name, ok := decodeHeaderValue(r.Header.Get("Mcp-Name"))
		switch {
		case !ok:
			message = "header mismatch: Mcp-Name header contains invalid Base64 encoding"
		case name == msg.Params.Name:
			next.ServeHTTP(w, r)
			return
		}
		if len(msg.ID) == 0 {
			msg.ID = json.RawMessage("null")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{
			"code": mcp.CodeHeaderMismatch, "message": message,
		}})
	})
}

// decodeHeaderValue undoes the =?base64?...?= wrapper SEP-2243 lets a client put
// around a header value; ok is false when the wrapped text is not Base64.
func decodeHeaderValue(v string) (string, bool) {
	inner, ok := strings.CutPrefix(v, "=?base64?")
	if !ok {
		return v, true
	}
	inner, ok = strings.CutSuffix(inner, "?=")
	if !ok {
		return v, true
	}
	b, err := base64.StdEncoding.DecodeString(inner)
	if err != nil {
		return "", false
	}
	return string(b), true
}
