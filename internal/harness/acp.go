package harness

import (
	"context"
	"encoding/json"
	"strings"
)

// acpParser drives an agent that speaks the Agent Client Protocol (ACP,
// https://agentclientprotocol.com) over stdio: JSON-RPC 2.0, one message per
// line. openh acts as the client. One instance handles one input:
//
//	initialize → session/new (or session/resume → session/load) →
//	[session/set_mode] → [session/set_model] → session/prompt → close stdin
//
// The agent's session/request_permission calls are answered through
// Request.Approve, which is what makes permission_mode "ask" work. Without
// an Approve callback they are denied.
type acpParser struct {
	req      Request
	nativeID string // ACP session id
	mode     string // ACP session mode to set before prompting, if any
	modeSet  bool
	ctx      context.Context
	in       *stdinWriter

	nextID    int
	pending   map[int]string // request id → method
	replaying bool           // session/load replays history; ignore it
	text      strings.Builder
	final     *Result
}

func newACPParser(req Request) *acpParser {
	return &acpParser{req: req, nativeID: req.NativeSessionID, pending: map[int]string{}}
}

type acpMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (p *acpParser) attach(ctx context.Context, in *stdinWriter) {
	p.ctx, p.in = ctx, in
	p.call("initialize", map[string]any{
		"protocolVersion": 1,
		// openh does not offer file system or terminal access to the agent;
		// the agent uses its own tools, gated by permission requests.
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
	})
}

func (p *acpParser) call(method string, params any) {
	p.nextID++
	p.pending[p.nextID] = method
	_ = p.in.writeJSON(map[string]any{"jsonrpc": "2.0", "id": p.nextID, "method": method, "params": params})
}

func (p *acpParser) reply(id json.RawMessage, result any) {
	_ = p.in.writeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (p *acpParser) replyError(id json.RawMessage, code int, msg string) {
	_ = p.in.writeJSON(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
}

func (p *acpParser) sessionParams() map[string]any {
	return map[string]any{"sessionId": p.nativeID, "cwd": p.req.WorkDir, "mcpServers": []any{}}
}

func (p *acpParser) finish(r Result) {
	r.NativeSessionID = p.nativeID
	p.final = &r
	p.in.close() // the agent exits when stdin closes
}

func (p *acpParser) parseLine(line []byte) []Event {
	var m acpMessage
	if err := json.Unmarshal(line, &m); err != nil {
		return nil
	}
	raw := json.RawMessage(append([]byte(nil), line...))
	switch {
	case m.Method != "" && len(m.ID) > 0: // request from the agent
		p.handleAgentRequest(m)
		return nil
	case m.Method != "": // notification
		if m.Method == "session/update" && !p.replaying {
			return p.handleUpdate(m.Params, raw)
		}
		return nil
	default: // response to one of our requests
		return p.handleResponse(m, raw)
	}
}

func (p *acpParser) handleResponse(m acpMessage, raw json.RawMessage) []Event {
	var id int
	if json.Unmarshal(m.ID, &id) != nil {
		return nil
	}
	method := p.pending[id]
	delete(p.pending, id)
	failed := m.Error != nil

	switch method {
	case "initialize":
		if failed {
			p.finish(Result{IsError: true, Text: "initialize failed: " + m.Error.Message})
			return []Event{{Type: EventError, Text: m.Error.Message, Raw: raw}}
		}
		if p.nativeID != "" {
			p.call("session/resume", p.sessionParams())
		} else {
			p.call("session/new", map[string]any{"cwd": p.req.WorkDir, "mcpServers": []any{}})
		}
	case "session/resume":
		if failed { // older agents: fall back to load, which replays history
			p.replaying = true
			p.call("session/load", p.sessionParams())
			return nil
		}
		p.startPrompt()
	case "session/load":
		p.replaying = false
		if failed {
			p.finish(Result{IsError: true, Text: "could not resume session: " + m.Error.Message})
			return []Event{{Type: EventError, Text: m.Error.Message, Raw: raw}}
		}
		p.startPrompt()
	case "session/new":
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if failed || json.Unmarshal(m.Result, &r) != nil || r.SessionID == "" {
			msg := "session/new failed"
			if failed {
				msg += ": " + m.Error.Message
			}
			p.finish(Result{IsError: true, Text: msg})
			return []Event{{Type: EventError, Text: msg, Raw: raw}}
		}
		p.nativeID = r.SessionID
		p.startPrompt()
		return []Event{{Type: EventSession, NativeID: r.SessionID, Raw: raw}}
	case "session/set_mode":
		// Best effort, like set_model.
		p.modeSet = true
		p.startPrompt()
	case "session/set_model":
		// Best effort: an unknown model leaves the agent's default in place.
		p.sendPrompt()
	case "session/prompt":
		if failed {
			p.finish(Result{IsError: true, Text: m.Error.Message})
			return []Event{{Type: EventError, Text: m.Error.Message, Raw: raw}}
		}
		var r struct {
			StopReason string `json:"stopReason"`
			Usage      *struct {
				InputTokens      int64 `json:"inputTokens"`
				OutputTokens     int64 `json:"outputTokens"`
				CachedReadTokens int64 `json:"cachedReadTokens"`
				TotalTokens      int64 `json:"totalTokens"`
			} `json:"usage"`
		}
		_ = json.Unmarshal(m.Result, &r)
		res := Result{Text: strings.TrimRight(p.text.String(), "\n"), IsError: r.StopReason == "refusal"}
		if r.Usage != nil {
			res.Usage = &Usage{InputTokens: r.Usage.InputTokens, OutputTokens: r.Usage.OutputTokens,
				CachedTokens: r.Usage.CachedReadTokens, TotalTokens: r.Usage.TotalTokens}
		}
		p.finish(res)
		return []Event{{Type: EventResult, Text: res.Text, Usage: res.Usage, Raw: raw}}
	}
	return nil
}

func (p *acpParser) startPrompt() {
	if p.mode != "" && !p.modeSet {
		p.call("session/set_mode", map[string]any{"sessionId": p.nativeID, "modeId": p.mode})
		return
	}
	if p.req.Model != "" {
		p.call("session/set_model", map[string]any{"sessionId": p.nativeID, "modelId": p.req.Model})
		return
	}
	p.sendPrompt()
}

func (p *acpParser) sendPrompt() {
	p.call("session/prompt", map[string]any{
		"sessionId": p.nativeID,
		"prompt":    []any{map[string]any{"type": "text", "text": p.req.Prompt}},
	})
}

type acpToolCall struct {
	ToolCallID string          `json:"toolCallId"`
	Name       string          `json:"name"` // Antigravity extension
	Title      string          `json:"title"`
	Kind       string          `json:"kind"`
	Status     string          `json:"status"`
	RawInput   json.RawMessage `json:"rawInput"`
}

func (t acpToolCall) tool() string {
	switch {
	case t.Name != "":
		return t.Name
	case t.Kind != "":
		return t.Kind
	}
	return t.Title
}

func (p *acpParser) handleUpdate(params, raw json.RawMessage) []Event {
	var u struct {
		Update struct {
			acpToolCall
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &u) != nil {
		return nil
	}
	up := u.Update
	switch up.SessionUpdate {
	case "agent_message_chunk":
		if up.Content.Type == "text" && up.Content.Text != "" {
			p.text.WriteString(up.Content.Text)
			return []Event{{Type: EventText, Text: up.Content.Text, Raw: raw}}
		}
	case "agent_thought_chunk":
		if up.Content.Text != "" {
			return []Event{{Type: EventThinking, Text: up.Content.Text, Raw: raw}}
		}
	case "tool_call":
		text := toolSummary(up.RawInput)
		if text == "" {
			text = up.Title
		}
		return []Event{{Type: EventToolUse, Tool: up.tool(), Text: text, Raw: raw}}
	case "tool_call_update":
		if up.Status == "completed" || up.Status == "failed" {
			return []Event{{Type: EventToolDone, Tool: up.tool(), Raw: raw}}
		}
	}
	return nil
}

func (p *acpParser) handleAgentRequest(m acpMessage) {
	if m.Method != "session/request_permission" {
		p.replyError(m.ID, -32601, "method not supported by openh: "+m.Method)
		return
	}
	var r struct {
		ToolCall acpToolCall `json:"toolCall"`
		Options  []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(m.Params, &r); err != nil {
		p.replyError(m.ID, -32602, "invalid params")
		return
	}
	pick := func(kinds ...string) string {
		for _, k := range kinds {
			for _, o := range r.Options {
				if o.Kind == k {
					return o.OptionID
				}
			}
		}
		return ""
	}
	go func() {
		var d PermissionDecision // deny unless asked and allowed
		if p.req.Approve != nil {
			d = p.req.Approve(p.ctx, PermissionRequest{Tool: r.ToolCall.tool(), Title: r.ToolCall.Title, Input: r.ToolCall.RawInput})
		}
		option := pick("reject_once", "reject_always")
		if d.Allow {
			option = pick("allow_once", "allow_always")
		}
		if option == "" || p.ctx.Err() != nil {
			p.reply(m.ID, map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
			return
		}
		p.reply(m.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": option}})
	}()
}

func (p *acpParser) result() Result {
	if p.final != nil {
		return *p.final
	}
	return Result{NativeSessionID: p.nativeID, Text: strings.TrimRight(p.text.String(), "\n")}
}
