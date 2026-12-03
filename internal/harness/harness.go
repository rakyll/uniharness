// Package harness defines the common interface that every wrapped coding
// agent harness (Claude Code, Codex, Antigravity CLI, ...) implements, plus a
// shared subprocess runner that drives a harness CLI in headless mode and
// normalizes its streaming JSON output into openh events.
package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// PermissionMode is a harness-agnostic description of how much autonomy the
// agent gets. Each adapter maps it onto its own CLI flags.
type PermissionMode string

const (
	// PermissionDefault uses the harness' own non-interactive default. Tools
	// that need approval will typically be refused because nobody can answer
	// the prompt in headless mode.
	PermissionDefault PermissionMode = "default"
	// PermissionPlan is read-only / planning mode.
	PermissionPlan PermissionMode = "plan"
	// PermissionAcceptEdits auto-approves file edits inside the workdir.
	PermissionAcceptEdits PermissionMode = "accept_edits"
	// PermissionBypass auto-approves everything. Dangerous; must be enabled
	// explicitly on the server.
	PermissionBypass PermissionMode = "bypass"
	// PermissionAsk forwards every permission prompt to the API client, which
	// approves or denies it. Requires Capabilities.Approvals.
	PermissionAsk PermissionMode = "ask"
)

// ParsePermissionMode validates a user-supplied permission mode.
func ParsePermissionMode(s string) (PermissionMode, error) {
	switch PermissionMode(s) {
	case "":
		return PermissionDefault, nil
	case PermissionDefault, PermissionPlan, PermissionAcceptEdits, PermissionBypass, PermissionAsk:
		return PermissionMode(s), nil
	}
	return "", fmt.Errorf("invalid permission_mode %q (want default, plan, accept_edits, ask or bypass)", s)
}

// EventType enumerates normalized event kinds emitted while a harness handles an input.
type EventType string

const (
	EventSession  EventType = "session"  // internal: native session id became known; not published
	EventText     EventType = "text"     // assistant text (delta or full block)
	EventThinking EventType = "thinking" // reasoning / thinking content
	EventToolUse  EventType = "tool_use" // the agent invoked a tool
	EventToolDone EventType = "tool_result"
	EventUsage    EventType = "usage"
	EventError    EventType = "error"
	EventResult   EventType = "result" // final answer for the input
)

// Event is a normalized streaming event. Raw always carries the original
// harness JSON line so clients can access harness-specific details.
type Event struct {
	Type     EventType       `json:"type"`
	Text     string          `json:"text,omitempty"`
	Tool     string          `json:"tool,omitempty"`
	NativeID string          `json:"-"` // internal: used to resume the harness session
	Usage    *Usage          `json:"usage,omitempty"`
	Raw      json.RawMessage `json:"raw,omitempty"`
}

// Usage is a best-effort token accounting summary.
type Usage struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
	CachedTokens int64 `json:"cached_tokens,omitempty"`
	TotalTokens  int64 `json:"total_tokens,omitempty"`
}

// Request describes one input sent to a harness.
type Request struct {
	Prompt          string
	WorkDir         string
	Model           string
	PermissionMode  PermissionMode
	NativeSessionID string               // empty on the first input
	MCPServers      map[string]MCPServer // validated; nil when none
	Env             map[string]string    // validated; added to the process environment

	// Approve is called when PermissionMode is PermissionAsk and the harness
	// asks for permission to use a tool. It blocks until the client decides
	// or ctx ends (which must be treated as a denial).
	Approve func(ctx context.Context, req PermissionRequest) PermissionDecision
}

// PermissionRequest is a harness asking whether it may use a tool.
type PermissionRequest struct {
	Tool  string          // tool name, e.g. "Bash" or "run_command"
	Title string          // short human readable summary, when available
	Input json.RawMessage // the tool's arguments
}

// PermissionDecision is the client's answer to a PermissionRequest.
type PermissionDecision struct {
	Allow   bool
	Message string // optional reason, shown to the agent on denial
}

// deny is the decision used when nobody answered.
func deny(msg string) PermissionDecision { return PermissionDecision{Message: msg} }

// Capabilities describes optional features a harness supports.
type Capabilities struct {
	// MCP reports whether per-session MCP servers can be configured.
	MCP bool `json:"mcp"`
	// Approvals reports whether permission_mode "ask" is supported, i.e.
	// permission prompts can be answered through the API.
	Approvals bool `json:"approvals"`
}

// Result summarizes how a harness handled one input.
type Result struct {
	NativeSessionID string `json:"-"` // internal: used to resume the harness session
	Text            string `json:"text"`
	Usage           *Usage `json:"usage,omitempty"`
	IsError         bool   `json:"is_error,omitempty"`
}

// Harness is implemented by every wrapped agent CLI.
type Harness interface {
	// Name is the stable identifier used in the API ("claude", "codex", "antigravity").
	Name() string
	// DisplayName is a human readable name.
	DisplayName() string
	// Binary returns the resolved executable path, or an error if unavailable.
	Binary() (string, error)
	// Capabilities reports optional features.
	Capabilities() Capabilities
	// Run sends one input to the harness, calling emit for each normalized event.
	Run(ctx context.Context, req Request, emit func(Event)) (Result, error)
}

// ErrNotFound is returned when a harness name is not registered.
var ErrNotFound = errors.New("agent not found")

// Compile-time interface checks.
var (
	_ Harness = (*Claude)(nil)
	_ Harness = (*Codex)(nil)
	_ Harness = (*Antigravity)(nil)
)

// Registry holds the set of available harnesses.
type Registry struct {
	mu sync.RWMutex
	m  map[string]Harness
}

// NewRegistry returns a registry containing the given harnesses.
func NewRegistry(hs ...Harness) *Registry {
	r := &Registry{m: make(map[string]Harness)}
	for _, h := range hs {
		r.Register(h)
	}
	return r
}

// Register adds (or replaces) a harness.
func (r *Registry) Register(h Harness) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.m[h.Name()] = h
}

// Get looks a harness up by name.
func (r *Registry) Get(name string) (Harness, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h, ok := r.m[name]
	if !ok {
		return nil, ErrNotFound
	}
	return h, nil
}

// List returns all harnesses sorted by name.
func (r *Registry) List() []Harness {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Harness, 0, len(r.m))
	for _, h := range r.m {
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}
