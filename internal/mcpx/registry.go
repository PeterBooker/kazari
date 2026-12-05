package mcpx

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/PeterBooker/kazari/internal/auth"
)

// Tool is a feature's tool, installed on each connection whose principal has its scope.
type Tool struct {
	Name        string
	Description string
	install     func(s *mcp.Server, env *Env, p auth.Principal)
}

// Define makes a Tool of t, which handle builds the handler of for each principal.
// writes says whether a call spends the write budget.
func Define[In, Out any](t mcp.Tool, description, scope string, writes func(In) bool, handle func(p auth.Principal) Handler[In, Out]) Tool {
	return Tool{Name: t.Name, Description: description, install: func(s *mcp.Server, env *Env, p auth.Principal) {
		tool := t
		tool.Description = description
		Add(s, env, p, &tool, scope, writes, handle(p))
	}}
}

// Install adds the tool to s for p.
func (t Tool) Install(s *mcp.Server, env *Env, p auth.Principal) { t.install(s, env, p) }

// Registry holds what features add to the MCP server: tools, a line of the
// instructions, a section of the skill, next steps for error codes, and events.
type Registry struct {
	tools        []Tool
	instructions []func(p auth.Principal) string
	skill        []string
	next         map[string]string
	events       []Events
}

func (g *Registry) AddTools(tools ...Tool) { g.tools = append(g.tools, tools...) }

// AddInstructions adds to the instructions a connection is given; line returns "" for a principal it is not for.
func (g *Registry) AddInstructions(line func(p auth.Principal) string) {
	g.instructions = append(g.instructions, line)
}

// AddSkill adds a section to SKILL.md, before its authoring conventions.
func (g *Registry) AddSkill(section string) { g.skill = append(g.skill, section) }

// AddNextSteps adds the next step for error codes, keyed as Env.Next.
func (g *Registry) AddNextSteps(next map[string]string) {
	if g.next == nil {
		g.next = map[string]string{}
	}
	maps.Copy(g.next, next)
}

func (g *Registry) AddEvents(e Events) { g.events = append(g.events, e) }

// The getters answer for a nil Registry as for an empty one.

func (g *Registry) Tools() []Tool {
	if g == nil {
		return nil
	}
	return g.tools
}

func (g *Registry) Instructions(p auth.Principal) string {
	if g == nil {
		return ""
	}
	var b strings.Builder
	for _, line := range g.instructions {
		b.WriteString(line(p))
	}
	return b.String()
}

func (g *Registry) Skill() string {
	if g == nil {
		return ""
	}
	return strings.Join(g.skill, "")
}

func (g *Registry) NextSteps() map[string]string {
	if g == nil {
		return nil
	}
	return g.next
}

func (g *Registry) Events() []Events {
	if g == nil {
		return nil
	}
	return g.events
}

// The Events extension's error codes.
const (
	CodeEventNotFound  = -32023
	CodeEventForbidden = -32024
)

// Events are a feature's events in the Events extension, offered to a principal with Scope.
type Events struct {
	Scope string
	Types []EventType
	// Arguments checks an events/poll's arguments, before anything else of the request.
	Arguments func(raw json.RawMessage) (any, error)
	Poll      func(ctx context.Context, p auth.Principal, req Poll) (Polled, error)
}

type EventType struct {
	Name          string         `json:"name"`
	Description   string         `json:"description"`
	Delivery      []string       `json:"delivery"`
	InputSchema   map[string]any `json:"inputSchema"`
	PayloadSchema map[string]any `json:"payloadSchema"`
}

// Poll is an events/poll of one of the Types; Arguments is what Events.Arguments
// returned, nil without arguments. Zero MaxAge and Limit are not given.
type Poll struct {
	Name      string
	Arguments any
	Cursor    string
	MaxAge    time.Duration
	Limit     int
}

type Polled struct {
	Events    []Occurrence
	Cursor    string
	Truncated bool
	HasMore   bool
}

type Occurrence struct {
	EventID   string `json:"eventId"`
	Name      string `json:"name"`
	Timestamp string `json:"timestamp"`
	Data      any    `json:"data"`
}
