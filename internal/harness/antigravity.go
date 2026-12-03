package harness

import (
	"context"
)

// Antigravity wraps Google's Antigravity (the `agy` CLI) through its Agent
// Client Protocol server:
//
//	agy acp [--dangerously-skip-permissions]
//
// ACP (unlike `agy --print`) streams the agent's thinking, reports tool calls
// with their arguments, and sends permission prompts as
// session/request_permission calls, so every permission mode uses it.
type Antigravity struct {
	// Path optionally overrides the binary location (default: "agy" on PATH).
	Path string
}

func (a *Antigravity) Name() string            { return "antigravity" }
func (a *Antigravity) DisplayName() string     { return "Antigravity" }
func (a *Antigravity) Binary() (string, error) { return lookBinary(a.Path, "agy") }

// Capabilities: agy only reads MCP servers from its global config
// (~/.gemini/config/mcp_config.json) and has no per-invocation flag, so
// per-session MCP servers are not supported.
func (a *Antigravity) Capabilities() Capabilities { return Capabilities{MCP: false, Approvals: true} }

// args returns the `agy` arguments and the ACP session mode for req.
func (a *Antigravity) args(req Request) (args []string, mode string) {
	args = []string{"acp"}
	switch req.PermissionMode {
	case PermissionAcceptEdits:
		mode = "accept-edits"
	case PermissionBypass:
		args = append(args, "--dangerously-skip-permissions")
	}
	// PermissionAsk keeps agy's "default" mode: ask before edits and commands.
	return args, mode
}

func (a *Antigravity) Run(ctx context.Context, req Request, emit func(Event)) (Result, error) {
	return runOnce(ctx, a, req, emit)
}

func (a *Antigravity) Start(req Request) (Process, error) {
	bin, err := a.Binary()
	if err != nil {
		return nil, err
	}
	args, mode := a.args(req)
	p := newACPParser(req)
	p.mode = mode
	lp, err := startProcess(command{bin: bin, args: args, dir: req.WorkDir, env: req.Env}, p)
	if err != nil {
		return nil, err
	}
	return lp, nil
}
