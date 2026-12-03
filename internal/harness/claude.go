package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
)

// Claude wraps Anthropic's Claude Code CLI (`claude`) in headless print mode:
//
//	claude -p --output-format stream-json --verbose [--resume ID] [--model M] < prompt
//
// With permission_mode "ask" it uses the CLI's streaming control protocol
// (the one the Claude Agent SDK uses for canUseTool): the input is sent as a
// stream-json user message and permission prompts arrive as control_request
// lines, answered with control_response lines on stdin:
//
//	claude -p --output-format stream-json --verbose --input-format stream-json --permission-prompt-tool stdio
type Claude struct {
	// Path optionally overrides the binary location (default: "claude" on PATH).
	Path string
}

func (c *Claude) Name() string               { return "claude" }
func (c *Claude) DisplayName() string        { return "Claude Code" }
func (c *Claude) Binary() (string, error)    { return lookBinary(c.Path, "claude") }
func (c *Claude) Capabilities() Capabilities { return Capabilities{MCP: true, Approvals: true} }

func (c *Claude) args(req Request) []string {
	// Claude Code omits thinking text in non-interactive runs unless the
	// display is set explicitly. Some providers still return it empty.
	args := []string{"-p", "--output-format", "stream-json", "--verbose", "--thinking-display", "summarized"}
	if req.NativeSessionID != "" {
		args = append(args, "--resume", req.NativeSessionID)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	switch req.PermissionMode {
	case PermissionPlan:
		args = append(args, "--permission-mode", "plan")
	case PermissionAcceptEdits:
		args = append(args, "--permission-mode", "acceptEdits")
	case PermissionBypass:
		args = append(args, "--dangerously-skip-permissions")
	case PermissionAsk:
		args = append(args, "--input-format", "stream-json", "--permission-prompt-tool", "stdio")
	}
	return args
}

func (c *Claude) Run(ctx context.Context, req Request, emit func(Event)) (Result, error) {
	bin, err := c.Binary()
	if err != nil {
		return Result{}, err
	}
	args := c.args(req)
	if len(req.MCPServers) > 0 {
		// MCP config may carry secrets (headers, env), so it goes into a
		// private temp file rather than onto the command line where other
		// local users could read it via ps.
		path, cleanup, err := writeTempJSON(req.MCPServers)
		if err != nil {
			return Result{}, err
		}
		defer cleanup()
		args = append(args, "--mcp-config", path)
	}
	p := &claudeParser{nativeID: req.NativeSessionID}
	cmd := command{bin: bin, args: args, dir: req.WorkDir, stdin: req.Prompt, env: req.Env}
	if req.PermissionMode == PermissionAsk {
		// The input goes in as a stream-json user message and stdin stays
		// open for control_response lines until the result arrives.
		msg, err := json.Marshal(map[string]any{
			"type":               "user",
			"message":            map[string]any{"role": "user", "content": req.Prompt},
			"parent_tool_use_id": nil,
			"session_id":         "default",
		})
		if err != nil {
			return Result{}, err
		}
		cmd.stdin, cmd.interactive = string(msg)+"\n", true
		p.approve = req.Approve
	}
	// The prompt is delivered on stdin so it can never be parsed as a flag.
	return runCommand(ctx, cmd, p, emit)
}

func writeTempJSON(servers map[string]MCPServer) (string, func(), error) {
	data, err := mcpConfigJSON(servers)
	if err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp("", "openh-mcp-*.json") // created with mode 0600
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.Remove(f.Name()) }
	if _, err := f.Write(data); err != nil {
		f.Close()
		cleanup()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return f.Name(), cleanup, nil
}

type claudeParser struct {
	nativeID string
	texts    []string
	final    *Result

	// Set in permission_mode "ask".
	approve func(context.Context, PermissionRequest) PermissionDecision
	ctx     context.Context
	in      *stdinWriter
}

func (p *claudeParser) attach(ctx context.Context, in *stdinWriter) { p.ctx, p.in = ctx, in }

// claudeControl is a control_request from the CLI.
type claudeControl struct {
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype  string          `json:"subtype"`
		ToolName string          `json:"tool_name"`
		Input    json.RawMessage `json:"input"`
	} `json:"request"`
}

// handleControl answers a control_request. Permission prompts are decided
// asynchronously so the output keeps being read while the client thinks.
func (p *claudeParser) handleControl(line []byte) {
	var c claudeControl
	if err := json.Unmarshal(line, &c); err != nil || p.in == nil {
		return
	}
	respond := func(response map[string]any) {
		_ = p.in.writeJSON(map[string]any{"type": "control_response", "response": response})
	}
	if c.Request.Subtype != "can_use_tool" || p.approve == nil {
		respond(map[string]any{"subtype": "error", "request_id": c.RequestID, "error": "unsupported control request"})
		return
	}
	go func() {
		d := p.approve(p.ctx, PermissionRequest{Tool: c.Request.ToolName, Input: c.Request.Input})
		decision := map[string]any{"behavior": "deny", "message": d.Message}
		if d.Allow {
			input := c.Request.Input
			if len(input) == 0 {
				input = json.RawMessage("{}")
			}
			decision = map[string]any{"behavior": "allow", "updatedInput": input}
		} else if d.Message == "" {
			decision["message"] = "Permission denied by the openh client."
		}
		respond(map[string]any{"subtype": "success", "request_id": c.RequestID, "response": decision})
	}()
}

type claudeLine struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Message   struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
	} `json:"message"`
	Result  string `json:"result"`
	IsError bool   `json:"is_error"`
	Usage   *struct {
		InputTokens     int64 `json:"input_tokens"`
		OutputTokens    int64 `json:"output_tokens"`
		CacheReadTokens int64 `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

func (p *claudeParser) parseLine(line []byte) []Event {
	if bytes.Contains(line, []byte(`"control_request"`)) {
		var t struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &t) == nil && t.Type == "control_request" {
			p.handleControl(line)
			return nil
		}
	}
	var l claudeLine
	if err := json.Unmarshal(line, &l); err != nil {
		return nil
	}
	raw := json.RawMessage(append([]byte(nil), line...))
	var out []Event
	if l.SessionID != "" && l.SessionID != p.nativeID {
		p.nativeID = l.SessionID
		out = append(out, Event{Type: EventSession, NativeID: l.SessionID, Raw: raw})
	}
	switch l.Type {
	case "assistant":
		for _, c := range l.Message.Content {
			switch c.Type {
			case "text":
				p.texts = append(p.texts, c.Text)
				out = append(out, Event{Type: EventText, Text: c.Text, Raw: raw})
			case "thinking":
				if c.Thinking != "" { // empty when the provider redacts it
					out = append(out, Event{Type: EventThinking, Text: c.Thinking, Raw: raw})
				}
			case "tool_use":
				out = append(out, Event{Type: EventToolUse, Tool: c.Name, Text: toolSummary(c.Input), Raw: raw})
			}
		}
	case "user":
		for _, c := range l.Message.Content {
			if c.Type == "tool_result" {
				out = append(out, Event{Type: EventToolDone, Raw: raw})
			}
		}
	case "result":
		r := Result{NativeSessionID: p.nativeID, Text: l.Result, IsError: l.IsError || l.Subtype != "success"}
		if l.Usage != nil {
			r.Usage = &Usage{
				InputTokens:  l.Usage.InputTokens,
				OutputTokens: l.Usage.OutputTokens,
				CachedTokens: l.Usage.CacheReadTokens,
				TotalTokens:  l.Usage.InputTokens + l.Usage.OutputTokens,
			}
		}
		p.final = &r
		out = append(out, Event{Type: EventResult, Text: r.Text, Usage: r.Usage, Raw: raw})
		if p.in != nil {
			p.in.close() // the input is done; let the CLI exit
		}
	}
	return out
}

func (p *claudeParser) result() Result {
	if p.final != nil {
		return *p.final
	}
	return Result{NativeSessionID: p.nativeID, Text: strings.Join(p.texts, "\n")}
}
