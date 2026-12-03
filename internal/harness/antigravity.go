package harness

import (
	"context"
	"encoding/json"
	"strings"
)

// Antigravity wraps Google's Antigravity (the `agy` CLI) in print mode:
//
//	agy --print=PROMPT --output-format stream-json [--conversation ID] [--model M] [--mode MODE]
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
//
// permission_mode "ask" runs `agy acp` instead of print mode, so permission
// prompts arrive as ACP session/request_permission calls.
func (a *Antigravity) Capabilities() Capabilities { return Capabilities{MCP: false, Approvals: true} }

func (a *Antigravity) args(req Request) []string {
	// "--print=VALUE" binds the prompt to the flag, so a prompt beginning
	// with a dash cannot be mistaken for another flag.
	args := []string{"--print=" + req.Prompt, "--output-format", "stream-json"}
	if req.NativeSessionID != "" {
		args = append(args, "--conversation", req.NativeSessionID)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	switch req.PermissionMode {
	case PermissionPlan:
		args = append(args, "--mode", "plan")
	case PermissionAcceptEdits:
		args = append(args, "--mode", "accept-edits")
	case PermissionBypass:
		args = append(args, "--dangerously-skip-permissions")
	}
	return args
}

func (a *Antigravity) Run(ctx context.Context, req Request, emit func(Event)) (Result, error) {
	bin, err := a.Binary()
	if err != nil {
		return Result{}, err
	}
	if req.PermissionMode == PermissionAsk {
		return runCommand(ctx, command{bin: bin, args: []string{"acp"}, dir: req.WorkDir, interactive: true, env: req.Env},
			newACPParser(req), emit)
	}
	return runCommand(ctx, command{bin: bin, args: a.args(req), dir: req.WorkDir, env: req.Env},
		&agyParser{nativeID: req.NativeSessionID}, emit)
}

type agyParser struct {
	nativeID string
	text     strings.Builder
	final    *Result
}

type agyUsage struct {
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	TotalTokens     int64 `json:"total_tokens"`
}

func (u *agyUsage) toUsage() *Usage {
	if u == nil {
		return nil
	}
	return &Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CachedTokens: u.CacheReadTokens, TotalTokens: u.TotalTokens}
}

type agyLine struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	StepUpdate     *struct {
		ConversationID string    `json:"conversation_id"`
		State          string    `json:"state"`
		StepType       string    `json:"step_type"`
		TextDelta      string    `json:"text_delta"`
		ThinkingDelta  string    `json:"thinking_delta"`
		Usage          *agyUsage `json:"usage"`
		ToolName       string    `json:"tool_name"`
		ToolInfo       *struct {
			Name       string          `json:"name"`
			Parameters json.RawMessage `json:"parameters"`
		} `json:"tool_info"`
	} `json:"step_update"`
	Result *struct {
		ConversationID string    `json:"conversation_id"`
		Status         string    `json:"status"`
		Response       string    `json:"response"`
		Usage          *agyUsage `json:"usage"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (p *agyParser) setID(id string, raw json.RawMessage) []Event {
	if id == "" || id == p.nativeID {
		return nil
	}
	p.nativeID = id
	return []Event{{Type: EventSession, NativeID: id, Raw: raw}}
}

func (p *agyParser) parseLine(line []byte) []Event {
	var l agyLine
	if err := json.Unmarshal(line, &l); err != nil {
		return nil
	}
	raw := json.RawMessage(append([]byte(nil), line...))
	var out []Event
	switch l.Event {
	case "init":
		out = append(out, p.setID(l.ConversationID, raw)...)
	case "step_update":
		s := l.StepUpdate
		if s == nil {
			return nil
		}
		out = append(out, p.setID(s.ConversationID, raw)...)
		switch s.StepType {
		case "user_input":
			// echo of our own prompt
		case "agent_response":
			if s.ThinkingDelta != "" {
				out = append(out, Event{Type: EventThinking, Text: s.ThinkingDelta, Raw: raw})
			}
			if s.TextDelta != "" {
				p.text.WriteString(s.TextDelta)
				out = append(out, Event{Type: EventText, Text: s.TextDelta, Raw: raw})
			}
		default:
			// Any other step (run_command, view_file, ...) is a tool step.
			tool, summary := s.StepType, ""
			if s.ToolInfo != nil {
				if s.ToolInfo.Name != "" {
					tool = s.ToolInfo.Name
				}
				summary = toolSummary(s.ToolInfo.Parameters)
			}
			if s.ToolName != "" {
				tool = s.ToolName
			}
			switch s.State {
			case "ACTIVE", "RUNNING", "PENDING":
				out = append(out, Event{Type: EventToolUse, Tool: tool, Text: summary, Raw: raw})
			case "DONE", "ERROR", "CANCELED":
				out = append(out, Event{Type: EventToolDone, Tool: tool, Raw: raw})
			}
		}
	case "result":
		r := l.Result
		if r == nil {
			return nil
		}
		out = append(out, p.setID(r.ConversationID, raw)...)
		res := Result{
			NativeSessionID: p.nativeID,
			Text:            strings.TrimRight(r.Response, "\n"),
			Usage:           r.Usage.toUsage(),
			IsError:         r.Status != "" && r.Status != "SUCCESS",
		}
		p.final = &res
		out = append(out, Event{Type: EventResult, Text: res.Text, Usage: res.Usage, Raw: raw})
	case "error":
		msg := ""
		if l.Error != nil {
			msg = l.Error.Message
		}
		out = append(out, Event{Type: EventError, Text: msg, Raw: raw})
	}
	return out
}

func (p *agyParser) result() Result {
	if p.final != nil {
		return *p.final
	}
	return Result{NativeSessionID: p.nativeID, Text: strings.TrimRight(p.text.String(), "\n")}
}
