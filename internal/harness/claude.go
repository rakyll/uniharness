package harness

import (
	"context"
	"encoding/json"
	"os"
	"strings"
)

// Claude wraps Anthropic's Claude Code CLI (`claude`) in headless print mode:
//
//	claude -p --output-format stream-json --verbose [--resume ID] [--model M] < prompt
type Claude struct {
	// Path optionally overrides the binary location (default: "claude" on PATH).
	Path string
}

func (c *Claude) Name() string               { return "claude" }
func (c *Claude) DisplayName() string        { return "Claude Code" }
func (c *Claude) Binary() (string, error)    { return lookBinary(c.Path, "claude") }
func (c *Claude) Capabilities() Capabilities { return Capabilities{MCP: true} }

func (c *Claude) args(req Request) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose"}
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
	// The prompt is delivered on stdin so it can never be parsed as a flag.
	return runCommand(ctx, command{bin: bin, args: args, dir: req.WorkDir, stdin: req.Prompt},
		&claudeParser{nativeID: req.NativeSessionID}, emit)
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
}

type claudeLine struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`
	Message   struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
			Name     string `json:"name"`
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
				out = append(out, Event{Type: EventThinking, Text: c.Thinking, Raw: raw})
			case "tool_use":
				out = append(out, Event{Type: EventToolUse, Tool: c.Name, Raw: raw})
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
	}
	return out
}

func (p *claudeParser) result() Result {
	if p.final != nil {
		return *p.final
	}
	return Result{NativeSessionID: p.nativeID, Text: strings.Join(p.texts, "\n")}
}
