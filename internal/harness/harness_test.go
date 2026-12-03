package harness

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func feed(p lineParser, lines string) []Event {
	var out []Event
	for _, l := range strings.Split(strings.TrimSpace(lines), "\n") {
		out = append(out, p.parseLine([]byte(strings.TrimSpace(l)))...)
	}
	return out
}

func types(evs []Event) []EventType {
	var t []EventType
	for _, e := range evs {
		t = append(t, e.Type)
	}
	return t
}

func TestClaudeParser(t *testing.T) {
	p := &claudeParser{}
	evs := feed(p, `
{"type":"system","subtype":"init","session_id":"abc-123","tools":[]}
{"type":"assistant","session_id":"abc-123","message":{"content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"Let me look."},{"type":"tool_use","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","session_id":"abc-123","message":{"content":[{"type":"tool_result","content":"a.go"}]}}
{"type":"result","subtype":"success","is_error":false,"result":"Done.","session_id":"abc-123","usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3}}
`)
	want := []EventType{EventSession, EventThinking, EventText, EventToolUse, EventToolDone, EventResult}
	if got := types(evs); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if e := evs[3]; e.Tool != "Bash" || e.Text != "ls" {
		t.Errorf("tool_use = %q %q, want Bash ls", e.Tool, e.Text)
	}
	r := p.result()
	if r.NativeSessionID != "abc-123" || r.Text != "Done." || r.IsError || r.Usage.TotalTokens != 15 || r.Usage.CachedTokens != 3 {
		t.Fatalf("result = %+v", r)
	}
}

func TestCodexParser(t *testing.T) {
	p := &codexParser{}
	evs := feed(p, `
{"type":"thread.started","thread_id":"0199a213-81c0"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"reasoning","text":"thinking"}}
{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"ls","status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"ls","exit_code":0,"status":"completed"}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"All good."}}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":20,"output_tokens":7}}
`)
	want := []EventType{EventSession, EventThinking, EventToolUse, EventToolDone, EventText, EventResult}
	if got := types(evs); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	r := p.result()
	if r.NativeSessionID != "0199a213-81c0" || r.Text != "All good." || r.Usage.TotalTokens != 107 {
		t.Fatalf("result = %+v", r)
	}
}

func TestCodexParserFailure(t *testing.T) {
	p := &codexParser{}
	feed(p, `{"type":"turn.failed","error":{"message":"boom"}}`)
	if !p.result().IsError {
		t.Fatal("expected IsError")
	}
}

func TestAntigravityParser(t *testing.T) {
	// Captured from `agy --print=... --output-format stream-json`.
	p := &agyParser{}
	evs := feed(p, `
{"event":"init","conversation_id":"9cef9e04","init":{"cwd":"/tmp","tools":["run_command"],"permission_mode":"request-review"}}
{"event":"step_update","step_update":{"conversation_id":"9cef9e04","step_index":0,"state":"DONE","step_type":"user_input"}}
{"event":"step_update","step_update":{"conversation_id":"9cef9e04","step_index":1,"state":"ACTIVE","step_type":"run_command"}}
{"event":"step_update","step_update":{"conversation_id":"9cef9e04","step_index":1,"state":"DONE","step_type":"run_command"}}
{"event":"step_update","step_update":{"conversation_id":"9cef9e04","step_index":2,"state":"ACTIVE","step_type":"agent_response","text_delta":"hi"}}
{"event":"step_update","step_update":{"conversation_id":"9cef9e04","step_index":2,"state":"DONE","step_type":"agent_response","text_delta":"\n","usage":{"input_tokens":14914,"output_tokens":24}}}
{"event":"result","result":{"conversation_id":"9cef9e04","status":"SUCCESS","response":"hi\n","num_turns":1,"usage":{"input_tokens":14914,"output_tokens":24,"total_tokens":14938}}}
`)
	want := []EventType{EventSession, EventToolUse, EventToolDone, EventText, EventText, EventResult}
	if got := types(evs); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	r := p.result()
	if r.NativeSessionID != "9cef9e04" || r.Text != "hi" || r.IsError || r.Usage.TotalTokens != 14938 {
		t.Fatalf("result = %+v", r)
	}
}

func TestArgs(t *testing.T) {
	req := Request{Prompt: "--evil prompt", WorkDir: "/w", Model: "m1", PermissionMode: PermissionAcceptEdits, NativeSessionID: "sid"}

	c := (&Claude{}).args(req)
	if slices.Contains(c, req.Prompt) {
		t.Errorf("claude: prompt must go via stdin, got args %v", c)
	}
	for _, want := range []string{"--resume", "sid", "--model", "m1", "acceptEdits"} {
		if !slices.Contains(c, want) {
			t.Errorf("claude args %v missing %q", c, want)
		}
	}

	x := (&Codex{}).args(req)
	if n := len(x); x[n-2] != "--" || x[n-1] != req.Prompt {
		t.Errorf("codex: prompt must follow --, got %v", x)
	}
	if i := slices.Index(x, "resume"); i < 0 || x[i+1] != "sid" {
		t.Errorf("codex: missing resume sid in %v", x)
	}
	if !slices.Contains(x, "--full-auto") {
		t.Errorf("codex: missing --full-auto in %v", x)
	}

	a := (&Antigravity{}).args(req)
	if a[0] != "--print="+req.Prompt {
		t.Errorf("agy: prompt must be bound to --print=, got %v", a)
	}
	for _, want := range []string{"--conversation", "sid", "--mode", "accept-edits"} {
		if !slices.Contains(a, want) {
			t.Errorf("agy args %v missing %q", a, want)
		}
	}
}

func TestParsePermissionMode(t *testing.T) {
	if m, err := ParsePermissionMode(""); err != nil || m != PermissionPlan {
		t.Fatal(m, err)
	}
	if _, err := ParsePermissionMode("yolo"); err == nil {
		t.Fatal("expected error")
	}
}

func TestDefaultPermissionModeRemoved(t *testing.T) {
	if _, err := ParsePermissionMode("default"); err == nil {
		t.Fatal(`"default" must no longer be a valid permission_mode`)
	}
}

func TestAgyToolStep(t *testing.T) {
	p := &agyParser{}
	evs := feed(p, `
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"ACTIVE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"git status","Cwd":"/w"}}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"tool","tool_name":"run_command"}}
`)
	want := []EventType{EventSession, EventToolUse, EventToolDone}
	if got := types(evs); !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if e := evs[1]; e.Tool != "run_command" || e.Text != "git status" {
		t.Errorf("tool_use = %q %q", e.Tool, e.Text)
	}
	if e := evs[2]; e.Tool != "run_command" {
		t.Errorf("tool_result tool = %q", e.Tool)
	}
}

func TestToolSummary(t *testing.T) {
	for in, want := range map[string]string{
		`{"command":"ls -la","description":"list"}`: "ls -la",
		`{"file_path":"/a/b.go"}`:                   "/a/b.go",
		`{"command":["bash","-lc","ls"]}`:           "bash -lc ls",
		`{"other":1}`:                               "",
		`not json`:                                  "",
	} {
		if got := toolSummary(json.RawMessage(in)); got != want {
			t.Errorf("toolSummary(%s) = %q, want %q", in, got, want)
		}
	}
}
