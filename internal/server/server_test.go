package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakyll/uniharness/api/v1alpha1"
	"github.com/rakyll/uniharness/internal/harness"
	"github.com/rakyll/uniharness/internal/session"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type echoHarness struct{}

func (echoHarness) Name() string            { return "echo" }
func (echoHarness) DisplayName() string     { return "Echo" }
func (echoHarness) Binary() (string, error) { return "/bin/echo", nil }
func (echoHarness) Run(ctx context.Context, req harness.Request, emit func(harness.Event)) (harness.Result, error) {
	emit(harness.Event{Type: harness.EventSession, NativeID: "n1"})
	emit(harness.Event{Type: harness.EventText, Text: req.Prompt})
	emit(harness.Event{Type: harness.EventResult, Text: req.Prompt})
	return harness.Result{NativeSessionID: "n1", Text: req.Prompt}, nil
}
func (echoHarness) Compact(ctx context.Context, req harness.Request, emit func(harness.Event)) (harness.Result, error) {
	return harness.Result{
		NativeSessionID: req.NativeSessionID,
		Usage:           &harness.Usage{InputTokens: 10, OutputTokens: 2, TotalTokens: 12},
	}, nil
}

type blockingHarness struct {
	started chan struct{}
	release chan struct{}
}

func (blockingHarness) Name() string            { return "block" }
func (blockingHarness) DisplayName() string     { return "Block" }
func (blockingHarness) Binary() (string, error) { return "/bin/true", nil }
func (b blockingHarness) Run(ctx context.Context, req harness.Request, emit func(harness.Event)) (harness.Result, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	select {
	case <-b.release:
		return harness.Result{NativeSessionID: "n1", Text: "done"}, nil
	case <-ctx.Done():
		return harness.Result{}, ctx.Err()
	}
}
func (blockingHarness) Compact(context.Context, harness.Request, func(harness.Event)) (harness.Result, error) {
	return harness.Result{}, nil
}

type askHarness struct{}

func (askHarness) Name() string            { return "ask" }
func (askHarness) DisplayName() string     { return "Ask" }
func (askHarness) Binary() (string, error) { return "/bin/true", nil }
func (askHarness) Run(ctx context.Context, req harness.Request, emit func(harness.Event)) (harness.Result, error) {
	dec := req.Approve(ctx, harness.PermissionRequest{
		Tool:  "Bash",
		Title: "echo hi",
		Input: json.RawMessage(`{"command":"echo hi"}`),
	})
	if !dec.Allow {
		return harness.Result{NativeSessionID: "n1", Text: "denied: " + dec.Message}, nil
	}
	emit(harness.Event{Type: harness.EventText, Text: "allowed"})
	return harness.Result{NativeSessionID: "n1", Text: "allowed"}, nil
}
func (askHarness) Compact(context.Context, harness.Request, func(harness.Event)) (harness.Result, error) {
	return harness.Result{}, nil
}

func newTestServerWithHarness(t *testing.T, h harness.Harness, cfg Config) (*httptest.Server, v1alpha1.AgentServiceClient, healthpb.HealthClient) {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mgr, err := session.NewManager(session.Config{WorkDir: t.TempDir(), Logger: log}, harness.NewRegistry(h))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agent = h.Name()
	cfg.Logger = log
	s, err := New(mgr, cfg)
	if err != nil {
		t.Fatal(err)
	}
	protos := new(http.Protocols)
	protos.SetHTTP1(true)
	protos.SetUnencryptedHTTP2(true)
	ts := httptest.NewUnstartedServer(s)
	ts.Config.Protocols = protos
	ts.Start()

	conn, err := grpc.NewClient(ts.Listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		ts.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Close()
		mgr.Shutdown()
		ts.Close()
	})
	return ts, v1alpha1.NewAgentServiceClient(conn), healthpb.NewHealthClient(conn)
}

func newTestServer(t *testing.T) *httptest.Server {
	ts, _, _ := newTestServerWithHarness(t, echoHarness{}, Config{})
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

func recvUntil(t *testing.T, stream grpc.ServerStreamingClient[v1alpha1.Event], stop func(*v1alpha1.Event) bool) []*v1alpha1.Event {
	t.Helper()
	var out []*v1alpha1.Event
	for {
		ev, err := stream.Recv()
		if err != nil {
			t.Fatalf("stream.Recv after %d events: %v", len(out), err)
		}
		out = append(out, ev)
		if stop(ev) {
			return out
		}
	}
}

func TestSendGetStreamAndDelete(t *testing.T) {
	_, client, _ := newTestServerWithHarness(t, echoHarness{}, Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := client.Send(ctx, &v1alpha1.SendRequest{
		Input:          &v1alpha1.InputEvent{Text: "hello"},
		PermissionMode: v1alpha1.PermissionMode_PERMISSION_MODE_ACCEPT_EDITS,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !isUUID(sess.GetId()) {
		t.Fatalf("id = %q, want UUID", sess.GetId())
	}
	if sess.GetAtespace() != "default" {
		t.Fatalf("atespace = %q, want default", sess.GetAtespace())
	}
	if sess.GetStatus() != v1alpha1.Status_STATUS_RUNNING {
		t.Fatalf("status = %v, want STATUS_RUNNING", sess.GetStatus())
	}
	if sess.GetPermissionMode() != v1alpha1.PermissionMode_PERMISSION_MODE_ACCEPT_EDITS {
		t.Fatalf("permission_mode = %v, want ACCEPT_EDITS", sess.GetPermissionMode())
	}

	stream, err := client.StreamEvents(ctx, &v1alpha1.StreamEventsRequest{SessionId: sess.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	evs := recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	if len(evs) != 5 {
		t.Fatalf("got %d events (%v), want 5", len(evs), evs)
	}
	for i, ev := range evs {
		if ev.GetSeq() != int64(i+1) {
			t.Fatalf("event %d seq = %d, want %d", i, ev.GetSeq(), i+1)
		}
	}
	if evs[0].GetStatus().GetStatus() != v1alpha1.Status_STATUS_RUNNING {
		t.Errorf("evs[0] = %v, want STATUS_RUNNING", evs[0])
	}
	if evs[1].GetInput().GetText() != "hello" {
		t.Errorf("evs[1] = %v, want input hello", evs[1])
	}
	if evs[2].GetOutput().GetText() != "hello" {
		t.Errorf("evs[2] = %v, want output hello", evs[2])
	}
	if evs[3].GetStatus().GetStatus() != v1alpha1.Status_STATUS_COMPLETED {
		t.Errorf("evs[3] = %v, want STATUS_COMPLETED", evs[3])
	}

	// Resume strictly after seq 3.
	resumed, err := client.StreamEvents(ctx, &v1alpha1.StreamEventsRequest{SessionId: sess.GetId(), SinceSeq: 3})
	if err != nil {
		t.Fatal(err)
	}
	tail := recvUntil(t, resumed, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	if len(tail) != 2 || tail[0].GetSeq() != 4 || tail[1].GetSeq() != 5 {
		t.Fatalf("tail = %v, want seq 4 and 5", tail)
	}

	got, err := client.GetSession(ctx, &v1alpha1.GetSessionRequest{SessionId: sess.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	if got.GetStatus() != v1alpha1.Status_STATUS_IDLE {
		t.Fatalf("status = %v, want STATUS_IDLE", got.GetStatus())
	}

	if _, err := client.DeleteSession(ctx, &v1alpha1.DeleteSessionRequest{SessionId: sess.GetId()}); err != nil {
		t.Fatal(err)
	}
	closed := recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_CLOSED
	})
	if closed[len(closed)-1].GetSeq() != 6 {
		t.Fatalf("closed seq = %d, want 6", closed[len(closed)-1].GetSeq())
	}
	if _, err := stream.Recv(); err != io.EOF {
		t.Fatalf("after STATUS_CLOSED recv = %v, want EOF", err)
	}
	if _, err := client.GetSession(ctx, &v1alpha1.GetSessionRequest{SessionId: sess.GetId()}); status.Code(err) != codes.NotFound {
		t.Fatalf("GetSession after delete = %v, want NotFound", err)
	}
}

func TestClientUUIDAndValidation(t *testing.T) {
	_, client, _ := newTestServerWithHarness(t, echoHarness{}, Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	const id = "5f0c9d4e-2b1a-4c3d-9e8f-0a1b2c3d4e5f"
	sess, err := client.Send(ctx, &v1alpha1.SendRequest{
		Atespace:  "default",
		SessionId: id,
		Input:     &v1alpha1.InputEvent{Text: "hi"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if sess.GetId() != id || sess.GetPermissionMode() != v1alpha1.PermissionMode_PERMISSION_MODE_ASK {
		t.Fatalf("sess = %v", sess)
	}

	// Wait for idle before checking mismatched permission_mode.
	stream, err := client.StreamEvents(ctx, &v1alpha1.StreamEventsRequest{SessionId: id})
	if err != nil {
		t.Fatal(err)
	}
	recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})

	for name, call := range map[string]func() error{
		"non-uuid": func() error {
			_, err := client.Send(ctx, &v1alpha1.SendRequest{SessionId: "not-a-uuid", Input: &v1alpha1.InputEvent{Text: "hi"}})
			return err
		},
		"other-atespace": func() error {
			_, err := client.Send(ctx, &v1alpha1.SendRequest{Atespace: "other", Input: &v1alpha1.InputEvent{Text: "hi"}})
			return err
		},
		"missing-input": func() error {
			_, err := client.Send(ctx, &v1alpha1.SendRequest{})
			return err
		},
		"blank-input": func() error {
			_, err := client.Send(ctx, &v1alpha1.SendRequest{Input: &v1alpha1.InputEvent{Text: "  "}})
			return err
		},
		"negative-since": func() error {
			s, err := client.StreamEvents(ctx, &v1alpha1.StreamEventsRequest{SessionId: id, SinceSeq: -1})
			if err != nil {
				return err
			}
			_, err = s.Recv()
			return err
		},
	} {
		if err := call(); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: got %v, want InvalidArgument", name, err)
		}
	}

	_, err = client.Send(ctx, &v1alpha1.SendRequest{
		SessionId:      id,
		Input:          &v1alpha1.InputEvent{Text: "again"},
		PermissionMode: v1alpha1.PermissionMode_PERMISSION_MODE_ACCEPT_EDITS,
	})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("mismatched permission_mode = %v, want FailedPrecondition", err)
	}
}

func TestPermissionFlow(t *testing.T) {
	_, client, _ := newTestServerWithHarness(t, askHarness{}, Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := client.Send(ctx, &v1alpha1.SendRequest{Input: &v1alpha1.InputEvent{Text: "run it"}})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.StreamEvents(ctx, &v1alpha1.StreamEventsRequest{SessionId: sess.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	evs := recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetPermissionRequest() != nil
	})
	pr := evs[len(evs)-1].GetPermissionRequest().GetRequest()
	if pr.GetTool() != "Bash" || pr.GetInput().AsMap()["command"] != "echo hi" {
		t.Fatalf("permission request = %v", pr)
	}

	got, err := client.GetSession(ctx, &v1alpha1.GetSessionRequest{SessionId: sess.GetId()})
	if err != nil || len(got.GetPendingPermissions()) != 1 || got.GetPendingPermissions()[0].GetId() != pr.GetId() {
		t.Fatalf("pending permissions = %v, err = %v", got.GetPendingPermissions(), err)
	}

	if _, err := client.AnswerPermission(ctx, &v1alpha1.AnswerPermissionRequest{SessionId: sess.GetId(), Id: pr.GetId()}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("unspecified decision = %v, want InvalidArgument", err)
	}
	if _, err := client.AnswerPermission(ctx, &v1alpha1.AnswerPermissionRequest{
		SessionId: sess.GetId(),
		Id:        "missing",
		Decision:  v1alpha1.PermissionDecision_PERMISSION_DECISION_ALLOW,
	}); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown permission id = %v, want NotFound", err)
	}
	if _, err := client.AnswerPermission(ctx, &v1alpha1.AnswerPermissionRequest{
		SessionId: sess.GetId(),
		Id:        pr.GetId(),
		Decision:  v1alpha1.PermissionDecision_PERMISSION_DECISION_ALLOW,
	}); err != nil {
		t.Fatal(err)
	}

	rest := recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	if rest[0].GetPermissionResponse().GetDecision() != v1alpha1.PermissionDecision_PERMISSION_DECISION_ALLOW {
		t.Fatalf("expected permission response ALLOW, got %v", rest[0])
	}
	if rest[1].GetOutput().GetText() != "allowed" {
		t.Fatalf("expected output allowed, got %v", rest[1])
	}
}

func TestBusyAndCancel(t *testing.T) {
	bh := blockingHarness{started: make(chan struct{}, 1), release: make(chan struct{})}
	defer close(bh.release)
	_, client, _ := newTestServerWithHarness(t, bh, Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := client.Send(ctx, &v1alpha1.SendRequest{Input: &v1alpha1.InputEvent{Text: "work"}})
	if err != nil {
		t.Fatal(err)
	}
	<-bh.started

	if _, err := client.Send(ctx, &v1alpha1.SendRequest{
		SessionId: sess.GetId(),
		Input:     &v1alpha1.InputEvent{Text: "second"},
	}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("busy send = %v, want FailedPrecondition", err)
	}

	stream, err := client.StreamEvents(ctx, &v1alpha1.StreamEventsRequest{SessionId: sess.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Cancel(ctx, &v1alpha1.CancelRequest{SessionId: sess.GetId()}); err != nil {
		t.Fatal(err)
	}
	evs := recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	foundCanceled := false
	for _, ev := range evs {
		if ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_CANCELED {
			foundCanceled = true
		}
	}
	if !foundCanceled {
		t.Fatalf("expected STATUS_CANCELED in %v", evs)
	}

	if _, err := client.Cancel(ctx, &v1alpha1.CancelRequest{SessionId: sess.GetId()}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("idle cancel = %v, want FailedPrecondition", err)
	}
}

func TestCompactSession(t *testing.T) {
	_, client, _ := newTestServerWithHarness(t, echoHarness{}, Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := client.Send(ctx, &v1alpha1.SendRequest{Input: &v1alpha1.InputEvent{Text: "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.StreamEvents(ctx, &v1alpha1.StreamEventsRequest{SessionId: sess.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})

	resp, err := client.CompactSession(ctx, &v1alpha1.CompactSessionRequest{SessionId: sess.GetId()})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetStatus() != v1alpha1.Status_STATUS_COMPLETED || resp.GetUsage().GetTotalTokens() != 12 {
		t.Fatalf("compaction = %v", resp)
	}
	evs := recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	for _, ev := range evs {
		if ev.GetInput() != nil {
			t.Fatalf("compaction emitted unexpected input event: %v", ev)
		}
	}
	if !evs[0].GetStatus().GetCompaction() {
		t.Fatalf("expected compaction=true on running event, got %v", evs[0])
	}
}

func TestGRPCHealthAndOldRoutesRemoved(t *testing.T) {
	ts, _, hc := newTestServerWithHarness(t, echoHarness{}, Config{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, svc := range []string{"", v1alpha1.AgentService_ServiceDesc.ServiceName} {
		resp, err := hc.Check(ctx, &healthpb.HealthCheckRequest{Service: svc})
		if err != nil || resp.GetStatus() != healthpb.HealthCheckResponse_SERVING {
			t.Fatalf("health(%q) = %v, %v", svc, resp, err)
		}
	}
	for _, path := range []string{"/healthz", "/v1/agents", "/v1/sessions"} {
		resp, _ := do(t, ts, http.MethodGet, path, "")
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestUIBridgeAndLocalOnly(t *testing.T) {
	ts := newTestServer(t)

	// Foreign Host rejected.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/ui/api/meta", nil)
	req.Host = "evil.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("foreign host = %d, want 403", resp.StatusCode)
	}

	// Non-JSON POST rejected.
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/ui/api/send", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "text/plain")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain POST = %d, want 415", resp.StatusCode)
	}

	resp, meta := do(t, ts, http.MethodGet, "/ui/api/meta", "")
	agents, _ := meta["agents"].([]any)
	if resp.StatusCode != http.StatusOK || meta["default_agent"] != "echo" || len(agents) != 1 {
		t.Fatalf("meta = %d %v", resp.StatusCode, meta)
	}
	first, _ := agents[0].(map[string]any)
	if first["name"] != "echo" || first["available"] != true {
		t.Fatalf("agents[0] = %v", first)
	}

	resp, sess := do(t, ts, http.MethodPost, "/ui/api/send", `{"input":{"text":"ping"},"permission_mode":"PERMISSION_MODE_ACCEPT_EDITS"}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("send = %d %v", resp.StatusCode, sess)
	}
	id, _ := sess["id"].(string)
	if !isUUID(id) {
		t.Fatalf("id = %q, want UUID", id)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/ui/api/sessions/"+id+"/events?since=0", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	defer sseResp.Body.Close()
	if !strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content-type = %q", sseResp.Header.Get("Content-Type"))
	}
	scanner := bufio.NewScanner(sseResp.Body)
	sawOutput := false
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		if strings.Contains(line, `"output"`) && strings.Contains(line, `"ping"`) {
			sawOutput = true
		}
		if strings.Contains(line, `"STATUS_IDLE"`) {
			break
		}
	}
	if !sawOutput {
		t.Fatal("did not observe output event in SSE stream")
	}

	resp, _ = do(t, ts, http.MethodDelete, "/ui/api/sessions/"+id, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", resp.StatusCode)
	}
}

type namedEchoHarness struct{ name string }

func (h namedEchoHarness) Name() string            { return h.name }
func (h namedEchoHarness) DisplayName() string     { return strings.ToUpper(h.name) }
func (h namedEchoHarness) Binary() (string, error) { return "/bin/echo", nil }
func (h namedEchoHarness) Run(ctx context.Context, req harness.Request, emit func(harness.Event)) (harness.Result, error) {
	emit(harness.Event{Type: harness.EventText, Text: h.name + ":" + req.Prompt})
	return harness.Result{NativeSessionID: h.name + "-1", Text: h.name + ":" + req.Prompt}, nil
}
func (h namedEchoHarness) Compact(context.Context, harness.Request, func(harness.Event)) (harness.Result, error) {
	return harness.Result{}, nil
}

func TestUIBridgeListsAndSelectsAgents(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	reg := harness.NewRegistry(namedEchoHarness{"agy"}, namedEchoHarness{"claude"}, namedEchoHarness{"codex"})
	mgr, err := session.NewManager(session.Config{WorkDir: t.TempDir(), Logger: log}, reg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(mgr, Config{Agent: "agy", Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	protos := new(http.Protocols)
	protos.SetHTTP1(true)
	protos.SetUnencryptedHTTP2(true)
	ts := httptest.NewUnstartedServer(s)
	ts.Config.Protocols = protos
	ts.Start()
	conn, err := grpc.NewClient(ts.Listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		ts.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(); mgr.Shutdown(); ts.Close() })

	resp, meta := do(t, ts, http.MethodGet, "/ui/api/meta", "")
	agents, _ := meta["agents"].([]any)
	if resp.StatusCode != http.StatusOK || meta["default_agent"] != "agy" || len(agents) != 3 {
		t.Fatalf("meta = %d %v", resp.StatusCode, meta)
	}

	resp, sess := do(t, ts, http.MethodPost, "/ui/api/send", `{"agent":"claude","input":{"text":"hi"}}`)
	if resp.StatusCode != http.StatusOK || sess["agent"] != "claude" {
		t.Fatalf("ui send = %d %v", resp.StatusCode, sess)
	}
	id, _ := sess["id"].(string)

	// Wait until idle, then verify a gRPC follow-up stays on claude.
	client := v1alpha1.NewAgentServiceClient(conn)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := client.StreamEvents(ctx, &v1alpha1.StreamEventsRequest{SessionId: id})
	if err != nil {
		t.Fatal(err)
	}
	recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	if _, err := client.Send(ctx, &v1alpha1.SendRequest{SessionId: id, Input: &v1alpha1.InputEvent{Text: "next"}}); err != nil {
		t.Fatal(err)
	}
	evs := recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	if evs[2].GetOutput().GetText() != "claude:next" {
		t.Fatalf("follow-up output = %q, want claude:next", evs[2].GetOutput().GetText())
	}

	// Switch agent via the x-agent incoming gRPC metadata header.
	codexCtx := metadata.AppendToOutgoingContext(ctx, "x-agent", "codex")
	if _, err := client.Send(codexCtx, &v1alpha1.SendRequest{SessionId: id, Input: &v1alpha1.InputEvent{Text: "switched"}}); err != nil {
		t.Fatal(err)
	}
	evs = recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	if !strings.HasPrefix(evs[2].GetOutput().GetText(), "codex:") {
		t.Fatalf("switched output = %q, want codex prefix", evs[2].GetOutput().GetText())
	}

	// Change permission_mode on a follow-up turn through the UI bridge.
	resp, sess = do(t, ts, http.MethodPost, "/ui/api/send", `{"session_id":"`+id+`","permission_mode":"PERMISSION_MODE_ACCEPT_EDITS","input":{"text":"auto"}}`)
	if resp.StatusCode != http.StatusOK || sess["permission_mode"] != "PERMISSION_MODE_ACCEPT_EDITS" {
		t.Fatalf("ui permission change = %d %v", resp.StatusCode, sess)
	}
	recvUntil(t, stream, func(ev *v1alpha1.Event) bool {
		return ev.GetStatus().GetStatus() == v1alpha1.Status_STATUS_IDLE
	})
	resp, _ = do(t, ts, http.MethodPost, "/ui/api/send", `{"session_id":"`+id+`","permission_mode":"PERMISSION_MODE_BYPASS","input":{"text":"nope"}}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("disallowed bypass via UI = %d, want 400", resp.StatusCode)
	}

	// Reject blank, duplicate, and unknown x-agent metadata values.
	for name, md := range map[string]metadata.MD{
		"blank":     metadata.Pairs("x-agent", " "),
		"duplicate": metadata.Pairs("x-agent", "agy", "x-agent", "claude"),
		"unknown":   metadata.Pairs("x-agent", "gpt"),
	} {
		callCtx := metadata.NewOutgoingContext(ctx, md)
		if _, err := client.Send(callCtx, &v1alpha1.SendRequest{Input: &v1alpha1.InputEvent{Text: "hi"}}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("x-agent %s = %v, want InvalidArgument", name, err)
		}
	}
}
