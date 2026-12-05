// Package mcpx is how a Kazari MCP tool runs: Add installs a typed handler on one
// connection's server, which checks the tool's scope, spends the credential's write
// budget and turns an error into its code and the next step to take. Features add
// tools, instructions and events to a Registry, which the MCP server offers beside
// its own.
package mcpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/errcode"
	"github.com/PeterBooker/kazari/internal/httpx"
	"github.com/PeterBooker/kazari/internal/ratelimit"
	"github.com/PeterBooker/kazari/internal/wire"
)

// Handler returns the structured result and a one-line summary for the text content.
type Handler[In, Out any] func(ctx context.Context, req *mcp.CallToolRequest, in In) (Out, string, error)

// Env is what a tool needs from the server that runs it.
type Env struct {
	// Writes is the user API's limiter, so a key has one write budget on both; nil disables it.
	Writes *ratelimit.Limiter
	Log    *slog.Logger
	// Next is the next step for an error code, or for "<tool>/<code>" where one tool's differs.
	Next map[string]string
	// NotFound may name what the caller meant in a not-found error; nil leaves the error as it is.
	NotFound func(ctx context.Context, p auth.Principal, req *mcp.CallToolRequest, err error) error
}

// Add skips a tool p lacks scope for: it would only cost tokens and a failed call. writes
// says whether a call spends the write budget. Text content is the summary then the
// result's JSON, unless the result is Contentful.
func Add[In, Out any](s *mcp.Server, env *Env, p auth.Principal, t *mcp.Tool, scope string, writes func(In) bool, h Handler[In, Out]) {
	if !p.HasScope(scope) {
		return
	}
	mcp.AddTool(s, t, func(ctx context.Context, req *mcp.CallToolRequest, in In) (res *mcp.CallToolResult, out Out, err error) {
		var zero Out
		defer env.Recover(ctx, t.Name, func(e error) { res, out, err = nil, zero, e })
		if err := RequireScope(p, scope); err != nil {
			return nil, zero, env.Fail(ctx, t.Name, err)
		}
		if writes(in) {
			if d := env.Writes.Reserve(ctx, ratelimit.CredentialKey(p)); d > 0 {
				return nil, zero, env.Fail(ctx, t.Name, &wire.Error{Code: errcode.RateLimited,
					Message: "too many writes; retry in " + ratelimit.RetryAfter(d) + "s"})
			}
		}
		out, summary, err := h(ctx, req, in)
		if ir, ok := errors.AsType[*InputRequired](err); ok {
			return &mcp.CallToolResult{InputRequests: ir.Requests}, zero, nil
		}
		if err != nil {
			if env.NotFound != nil {
				err = env.NotFound(ctx, p, req, err)
			}
			return nil, zero, env.Fail(ctx, t.Name, err)
		}
		if c, ok := any(out).(Contentful); ok {
			return &mcp.CallToolResult{Content: c.Blocks()}, out, nil
		}
		if w, ok := any(out).(Warned); ok {
			for _, line := range w.WarningLines() {
				summary += "\nWarning: " + line
			}
		}
		// Unescaped, "<" costs one byte of the model's context instead of six.
		var js strings.Builder
		enc := json.NewEncoder(&js)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(out); err != nil {
			return nil, zero, fmt.Errorf("mcpserver: %s: encode result: %w", t.Name, err)
		}
		res = &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: summary},
			&mcp.TextContent{Text: strings.TrimSuffix(js.String(), "\n")},
		}}
		if m, ok := any(out).(WithMeta); ok {
			res.Meta = m.Meta()
		}
		return res, out, nil
	})
}

// Contentful results bring their own content blocks instead of summary and JSON.
type Contentful interface{ Blocks() []mcp.Content }

// Warned results add their warnings to the summary.
type Warned interface{ WarningLines() []string }

// WithMeta results carry _meta for the user's client, which the model does not see.
type WithMeta interface{ Meta() mcp.Meta }

// InputRequired becomes an input_required result (SEP-2322); the client calls again with answers.
type InputRequired struct{ Requests mcp.InputRequestMap }

func (*InputRequired) Error() string { return "mcpserver: input required" }

// Recover, deferred, turns a panic into an internal error: the SDK runs handlers
// outside middleware.Recover's reach, so it would end the process.
func (env *Env) Recover(ctx context.Context, name string, fail func(error)) {
	v := recover()
	if v == nil {
		return
	}
	env.Log.ErrorContext(ctx, "mcp handler panicked", "tool", name, "panic", v, "stack", string(debug.Stack()))
	fail(&ToolError{Err: wire.Error{Code: errcode.Internal, Message: "internal error"}, Next: env.Next[errcode.Internal],
		Cause: fmt.Errorf("panic: %v", v)})
}

func RequireScope(p auth.Principal, scope string) error {
	if !p.HasScope(scope) {
		return artifact.Errorf(artifact.ErrForbidden, "scope %q required", scope)
	}
	return nil
}

// ToolError is what a failed call returns: the code, the message and the next step.
type ToolError struct {
	Err   wire.Error
	Next  string
	Cause error
}

func (e *ToolError) Error() string {
	s := e.Err.Code + ": " + e.Err.Message
	if e.Err.Current != nil {
		s += fmt.Sprintf(" (current=%d: resend this path from offset %d)", *e.Err.Current, *e.Err.Current)
	}
	if e.Next != "" {
		s += "\nNext step: " + e.Next
	}
	return s
}

func (e *ToolError) Unwrap() error { return e.Cause }

// Fail logs internal errors, since httpx.Error hides their message.
func (env *Env) Fail(ctx context.Context, tool string, err error) error {
	var e wire.Error
	if wire, ok := errors.AsType[*wire.Error](err); ok {
		e = *wire
	} else {
		_, e = httpx.Error(err)
	}
	if e.Code == errcode.Internal {
		env.Log.ErrorContext(ctx, "mcp tool failed", "tool", tool, "err", err)
	}
	e.Message = strings.TrimPrefix(e.Message, e.Code+": ")
	// A code can mean another next step for one tool than for the rest.
	next, ok := env.Next[tool+"/"+e.Code]
	if !ok {
		next = env.Next[e.Code]
	}
	return &ToolError{Err: e, Next: next, Cause: err}
}

// Annotations: every tool works on a closed world.
func Annotations(title string, readOnly, destructive, idempotent bool) *mcp.ToolAnnotations {
	a := &mcp.ToolAnnotations{Title: title, ReadOnlyHint: readOnly, IdempotentHint: idempotent, OpenWorldHint: new(false)}
	if !readOnly {
		a.DestructiveHint = new(destructive)
	}
	return a
}

// CountNoun is "1 thread" or "3 threads"; with a plural, "1 is" or "3 are".
func CountNoun(n int, singular string, plural ...string) string {
	word := singular + "s"
	if len(plural) > 0 {
		word = plural[0]
	}
	if n == 1 {
		word = singular
	}
	return strconv.Itoa(n) + " " + word
}
