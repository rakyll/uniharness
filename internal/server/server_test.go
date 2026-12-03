package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakyll/openh/internal/harness"
	"github.com/rakyll/openh/internal/session"
)

type echoHarness struct{}

func (echoHarness) Name() string                       { return "echo" }
func (echoHarness) DisplayName() string                { return "Echo" }
func (echoHarness) Binary() (string, error)            { return "/bin/echo", nil }
func (echoHarness) Capabilities() harness.Capabilities { return harness.Capabilities{Approvals: true} }
func (echoHarness) Run(ctx context.Context, req harness.Request, emit func(harness.Event)) (harness.Result, error) {
	emit(harness.Event{Type: harness.EventSession, NativeID: "n1"})
	emit(harness.Event{Type: harness.EventText, Text: req.Prompt})
	return harness.Result{NativeSessionID: "n1", Text: req.Prompt}, nil
}

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr, err := session.NewManager(session.Config{AllowedRoots: []string{t.TempDir()}, Logger: log}, harness.NewRegistry(echoHarness{}))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(mgr, Config{Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(func() { ts.Close(); mgr.Shutdown() })
	return ts
}

func do(t *testing.T, ts *httptest.Server, method, path, body string) (*http.Response, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&m)
	return resp, m
}

func TestNoAuthAndHeaders(t *testing.T) {
	ts := newTestServer(t)
	if r, _ := do(t, ts, "GET", "/healthz", ""); r.StatusCode != 200 {
		t.Fatalf("healthz = %d", r.StatusCode)
	}
	// No credentials are needed.
	r, _ := do(t, ts, "GET", "/v1/agents", "")
	if r.StatusCode != 200 {
		t.Fatalf("no auth = %d", r.StatusCode)
	}
	// There is no endpoint that lists sessions.
	if r, _ := do(t, ts, "GET", "/v1/sessions", ""); r.StatusCode != 405 {
		t.Fatalf("GET /v1/sessions = %d, want 405", r.StatusCode)
	}
	if r.Header.Get("X-Content-Type-Options") != "nosniff" || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("missing security headers")
	}
	if r, m := do(t, ts, "PUT", "/v1/sessions", ""); r.StatusCode != 405 || m["error"] == nil {
		t.Fatalf("PUT = %d %v, want 405 JSON error", r.StatusCode, m)
	}
	if r, m := do(t, ts, "GET", "/v1/nope", ""); r.StatusCode != 404 || m["error"] == nil {
		t.Fatalf("unknown path = %d %v, want 404 JSON error", r.StatusCode, m)
	}
}

func TestLocalOnly(t *testing.T) {
	ts := newTestServer(t)
	send := func(method, path, host, contentType, body string) int {
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		if host != "" {
			req.Host = host
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	// DNS rebinding: the attacker's domain name shows up in Host.
	for _, host := range []string{"evil.example", "localhost.evil.example", "evil.example:7777"} {
		if code := send("GET", "/v1/agents", host, "", ""); code != 403 {
			t.Errorf("Host %q = %d, want 403", host, code)
		}
	}
	for _, host := range []string{"localhost:7777", "LOCALHOST", "127.0.0.1:7777", "[::1]:7777", "10.1.2.3"} {
		if code := send("GET", "/v1/agents", host, "", ""); code != 200 {
			t.Errorf("Host %q = %d, want 200", host, code)
		}
	}
	// Cross-site form posts (no JSON content type) cannot start or cancel work.
	body := `{"agent":"echo","input":"hi"}`
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
		if code := send("POST", "/v1/sessions", "", ct, body); code != 415 {
			t.Errorf("Content-Type %q = %d, want 415", ct, code)
		}
	}
	if code := send("POST", "/v1/sessions/x/cancel", "", "text/plain", ""); code != 415 {
		t.Errorf("cancel without JSON content type = %d, want 415", code)
	}
	if code := send("POST", "/v1/sessions", "", "application/json; charset=utf-8", body); code != 200 {
		t.Errorf("JSON with charset = %d, want 200", code)
	}
}

func TestSessionFlow(t *testing.T) {
	ts := newTestServer(t)

	// The first input creates the session; without an id, a UUID is generated.
	r, m := do(t, ts, "POST", "/v1/sessions", `{"agent":"echo","input":"hello"}`)
	if r.StatusCode != 200 || m["status"] != "completed" || m["output"] != "hello" {
		t.Fatalf("first input = %d %v", r.StatusCode, m)
	}
	id, _ := m["session_id"].(string)
	if len(id) != 36 || r.Header.Get("Location") != "/v1/sessions/"+id {
		t.Fatalf("session_id = %q, Location = %q", id, r.Header.Get("Location"))
	}
	for _, k := range []string{"exec_id", "result", "prompt"} {
		if _, ok := m[k]; ok {
			t.Fatalf("response must not contain %q: %v", k, m)
		}
	}

	// Follow-up inputs only need the session id...
	if r, m := do(t, ts, "POST", "/v1/sessions/"+id, `{"input":"again"}`); r.StatusCode != 200 || m["output"] != "again" {
		t.Fatalf("follow-up = %d %v", r.StatusCode, m)
	}
	// ...may repeat matching configuration...
	if r, m := do(t, ts, "POST", "/v1/sessions/"+id, `{"agent":"echo","permission_mode":"ask","input":"same"}`); r.StatusCode != 200 {
		t.Fatalf("matching config = %d %v", r.StatusCode, m)
	}
	// ...but must not change it.
	if r, m := do(t, ts, "POST", "/v1/sessions/"+id, `{"permission_mode":"accept_edits","input":"x"}`); r.StatusCode != 409 {
		t.Fatalf("changed config = %d %v, want 409", r.StatusCode, m)
	}

	if r, _ := do(t, ts, "POST", "/v1/sessions/"+id, `{"prompt":"hi"}`); r.StatusCode != 400 {
		t.Fatalf("legacy prompt field = %d, want 400", r.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	evReq, _ := http.NewRequestWithContext(ctx, "GET", ts.URL+"/v1/sessions/"+id+"/events", nil)
	if resp, err := http.DefaultClient.Do(evReq); err != nil || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events route: %v", err)
	} else {
		resp.Body.Close()
	}

	_, m = do(t, ts, "GET", "/v1/sessions/"+id, "")
	lr, _ := m["last_result"].(map[string]any)
	if m["status"] != "idle" || m["id"] != id || lr == nil || lr["input"] != "same" {
		t.Fatalf("session = %v", m)
	}

	// Invalid first inputs create nothing.
	for i, body := range []string{
		`{"input":"no harness"}`,
		`{"agent":"echo","input":"   "}`,
		`{"agent":"echo","workdir":"/etc","input":"x"}`,
		`{"agent":"echo","bogus":1,"input":"x"}`,
		`{"agent":"echo","mcp_servers":{"x":{"url":"https://x.example/mcp"}},"input":"x"}`, // echo has no MCP
		`{"agent":"echo","input":"x","mode":"wait"}`,
	} {
		path := fmt.Sprintf("/v1/sessions/invalid-%d", i)
		if r, m := do(t, ts, "POST", path, body); r.StatusCode != 400 {
			t.Errorf("%s = %d %v, want 400", body, r.StatusCode, m)
		}
		if r, _ := do(t, ts, "GET", path, ""); r.StatusCode != 404 {
			t.Errorf("%s created a session", body)
		}
	}

	if r, _ = do(t, ts, "DELETE", "/v1/sessions/"+id, ""); r.StatusCode != 204 {
		t.Fatalf("delete = %d", r.StatusCode)
	}
	if r, _ = do(t, ts, "GET", "/v1/sessions/"+id, ""); r.StatusCode != 404 {
		t.Fatalf("get deleted = %d", r.StatusCode)
	}
}

func TestStreamInput(t *testing.T) {
	ts := newTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Streaming the first input of a new session; its id comes back in Location.
	req, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/v1/sessions", strings.NewReader(`{"agent":"echo","input":"hi","mode":"stream"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	if !strings.HasPrefix(resp.Header.Get("Location"), "/v1/sessions/") {
		t.Fatalf("Location = %q", resp.Header.Get("Location"))
	}
	var events []string
	var last string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if e, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			events = append(events, e)
		}
		if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			last = d
		}
	}
	if !strings.Contains(last, `"status":"completed"`) {
		t.Fatalf("final status event = %s", last)
	}
	want := "status,text,status"
	if got := strings.Join(events, ","); got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
}

func TestLimiter(t *testing.T) {
	l := newLimiter(1, 2)
	now := time.Now()
	if !l.allow("a", now) || !l.allow("a", now) || l.allow("a", now) {
		t.Fatal("burst not enforced")
	}
	if !l.allow("b", now) {
		t.Fatal("keys must be independent")
	}
	if !l.allow("a", now.Add(1100*time.Millisecond)) {
		t.Fatal("tokens not refilled")
	}
}

func TestClientSessionID(t *testing.T) {
	ts := newTestServer(t)
	// The first input to an unknown id creates the session with that id.
	r, m := do(t, ts, "POST", "/v1/sessions/build-42", `{"agent":"echo","input":"hi"}`)
	if r.StatusCode != 200 || m["session_id"] != "build-42" || r.Header.Get("Location") != "/v1/sessions/build-42" {
		t.Fatalf("first input with id = %d %v", r.StatusCode, m)
	}
	if r, m := do(t, ts, "POST", "/v1/sessions/build-42", `{"input":"again"}`); r.StatusCode != 200 || m["session_id"] != "build-42" {
		t.Fatalf("follow-up = %d %v", r.StatusCode, m)
	}
	if r, m := do(t, ts, "POST", "/v1/sessions/build-42", `{"agent":"claude","input":"x"}`); r.StatusCode != 409 ||
		m["error"].(map[string]any)["message"] != `session "build-42" uses agent "echo" and cannot switch to "claude"; start a new session instead` {
		t.Fatalf("switching agent = %d %v, want 409", r.StatusCode, m)
	}
	// The session is untouched and still answers with its original harness.
	if _, m := do(t, ts, "GET", "/v1/sessions/build-42", ""); m["agent"] != "echo" {
		t.Fatalf("agent changed: %v", m)
	}
	if r, m := do(t, ts, "POST", "/v1/sessions/unknown", `{"input":"x"}`); r.StatusCode != 400 {
		t.Fatalf("unknown id without harness = %d %v, want 400", r.StatusCode, m)
	}
	if r, _ := do(t, ts, "POST", "/v1/sessions/..bad", `{"agent":"echo","input":"x"}`); r.StatusCode != 400 {
		t.Fatalf("invalid id = %d", r.StatusCode)
	}
}

func TestBackgroundMode(t *testing.T) {
	ts := newTestServer(t)
	r, m := do(t, ts, "POST", "/v1/sessions", `{"agent":"echo","input":"bg","mode":"background"}`)
	if r.StatusCode != 202 || m["status"] != "running" || m["session_id"] == "" {
		t.Fatalf("background = %d %v", r.StatusCode, m)
	}
	if r, _ := do(t, ts, "POST", "/v1/sessions", `{"agent":"echo","input":"x","mode":"async"}`); r.StatusCode != 400 {
		t.Fatalf("old async mode = %d, want 400", r.StatusCode)
	}
}

// noAskHarness is an echoHarness that cannot ask for permission.
type noAskHarness struct{ echoHarness }

func (noAskHarness) Name() string                       { return "noask" }
func (noAskHarness) Capabilities() harness.Capabilities { return harness.Capabilities{} }

type askingHarness struct{}

func (askingHarness) Name() string            { return "asker" }
func (askingHarness) DisplayName() string     { return "Asker" }
func (askingHarness) Binary() (string, error) { return "/bin/true", nil }
func (askingHarness) Capabilities() harness.Capabilities {
	return harness.Capabilities{Approvals: true}
}
func (askingHarness) Run(ctx context.Context, req harness.Request, emit func(harness.Event)) (harness.Result, error) {
	d := req.Approve(ctx, harness.PermissionRequest{Tool: "Bash", Title: "make deploy", Input: json.RawMessage(`{"command":"make deploy"}`)})
	if d.Allow {
		return harness.Result{Text: "deployed"}, nil
	}
	return harness.Result{Text: "skipped: " + d.Message}, nil
}

func TestPermissionAPI(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr, err := session.NewManager(session.Config{AllowedRoots: []string{t.TempDir()}, Logger: log},
		harness.NewRegistry(askingHarness{}, noAskHarness{}))
	if err != nil {
		t.Fatal(err)
	}
	srv, _ := New(mgr, Config{Logger: log})
	ts := httptest.NewServer(srv)
	t.Cleanup(func() { ts.Close(); mgr.Shutdown() })

	if r, m := do(t, ts, "POST", "/v1/sessions", `{"agent":"noask","permission_mode":"ask","input":"x"}`); r.StatusCode != 400 {
		t.Fatalf("ask on harness without approvals = %d %v", r.StatusCode, m)
	}
	if r, m := do(t, ts, "POST", "/v1/sessions", `{"agent":"noask","input":"x"}`); r.StatusCode != 400 || !strings.Contains(fmt.Sprint(m), "accept_edits") {
		t.Fatalf("default mode on harness without approvals = %d %v", r.StatusCode, m)
	}
	if _, m := do(t, ts, "GET", "/v1/agents", ""); !strings.Contains(fmt.Sprint(m), "approvals:true") {
		t.Fatalf("agents = %v", m)
	}

	r, m := do(t, ts, "POST", "/v1/sessions/deploy", `{"agent":"asker","permission_mode":"ask","input":"deploy it","mode":"background"}`)
	if r.StatusCode != 202 {
		t.Fatalf("background input = %d %v", r.StatusCode, m)
	}
	var pending map[string]any
	for i := 0; i < 500 && pending == nil; i++ {
		_, m = do(t, ts, "GET", "/v1/sessions/deploy", "")
		if pp, _ := m["pending_permissions"].([]any); len(pp) == 1 {
			pending = pp[0].(map[string]any)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pending == nil || pending["tool"] != "Bash" || pending["title"] != "make deploy" {
		t.Fatalf("pending = %v", pending)
	}
	id := pending["id"].(string)

	for _, bad := range []string{
		`{"id":"` + id + `","decision":"maybe"}`,
		`{"decision":"allow"}`,
	} {
		if r, _ := do(t, ts, "POST", "/v1/sessions/deploy/permission", bad); r.StatusCode != 400 {
			t.Errorf("%s = %d, want 400", bad, r.StatusCode)
		}
	}
	if r, _ := do(t, ts, "POST", "/v1/sessions/deploy/permission", `{"id":"nope","decision":"allow"}`); r.StatusCode != 404 {
		t.Fatalf("unknown request = %d", r.StatusCode)
	}
	if r, m := do(t, ts, "POST", "/v1/sessions/deploy/permission", `{"id":"`+id+`","decision":"allow"}`); r.StatusCode != 200 || m["decision"] != "allow" {
		t.Fatalf("answer = %d %v", r.StatusCode, m)
	}
	for i := 0; i < 500; i++ {
		_, m = do(t, ts, "GET", "/v1/sessions/deploy", "")
		if m["status"] == "idle" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lr, _ := m["last_result"].(map[string]any); lr == nil || lr["output"] != "deployed" {
		t.Fatalf("session = %v", m)
	}
}

func TestSessionEnvAPI(t *testing.T) {
	ts := newTestServer(t)
	r, m := do(t, ts, "POST", "/v1/sessions/withenv", `{"agent":"echo","env":{"OPENAI_API_KEY":"sk-very-secret","REGION":"us"},"input":"hi"}`)
	if r.StatusCode != 200 {
		t.Fatalf("first input with env = %d %v", r.StatusCode, m)
	}
	req, _ := http.NewRequest("GET", ts.URL+"/v1/sessions/withenv", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), "sk-very-secret") {
		t.Fatalf("env value leaked in session: %s", body)
	}
	if !strings.Contains(string(body), `"OPENAI_API_KEY"`) {
		t.Fatalf("env names missing: %s", body)
	}
	if r, _ := do(t, ts, "POST", "/v1/sessions", `{"agent":"echo","env":{"LD_PRELOAD":"/x.so"},"input":"hi"}`); r.StatusCode != 400 {
		t.Fatalf("blocked env = %d", r.StatusCode)
	}
}

func TestDefaultPermissionModeIsAsk(t *testing.T) {
	ts := newTestServer(t)
	if r, m := do(t, ts, "POST", "/v1/sessions/asked", `{"agent":"echo","input":"hi"}`); r.StatusCode != 200 {
		t.Fatalf("first input = %d %v", r.StatusCode, m)
	}
	if _, m := do(t, ts, "GET", "/v1/sessions/asked", ""); m["permission_mode"] != "ask" {
		t.Fatalf("permission_mode = %v, want ask", m["permission_mode"])
	}
	if r, _ := do(t, ts, "POST", "/v1/sessions", `{"agent":"echo","permission_mode":"plan","input":"hi"}`); r.StatusCode != 400 {
		t.Fatalf("plan mode = %d, want 400", r.StatusCode)
	}
}
