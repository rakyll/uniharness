package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rakyll/uniharness/internal/harness"
)

func persistentManager(t *testing.T, root, dir string, h harness.Harness) *Manager {
	t.Helper()
	m, err := NewManager(Config{WorkDir: root, SessionsDir: dir}, harness.NewRegistry(h))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSessionsSurviveRestart(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "sessions")
	f := &fakeHarness{reqs: make(chan harness.Request, 4)}

	m1 := persistentManager(t, root, dir, f)
	env := map[string]string{"API_KEY": "secret"}
	p, err := m1.Input("keep-me", CreateOptions{Agent: "fake", PermissionMode: "accept_edits", Env: env}, "hello")
	if err != nil {
		t.Fatal(err)
	}
	<-p.Done()
	<-f.reqs
	m1.Shutdown()

	// Files are private to the user.
	for path, want := range map[string]os.FileMode{
		dir:                           0o700,
		filepath.Join(dir, "keep-me"): 0o700,
		filepath.Join(dir, "keep-me", "session.json"): 0o600,
		filepath.Join(dir, "keep-me", "events.jsonl"): 0o600,
	} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", path, fi.Mode().Perm(), want)
		}
	}

	m2 := persistentManager(t, root, dir, f)
	t.Cleanup(m2.Shutdown)
	s, err := m2.Get("keep-me")
	if err != nil {
		t.Fatal(err)
	}
	info := s.Info()
	if info.Status != StatusIdle || info.PermissionMode != "accept_edits" || info.LastResult == nil ||
		info.LastResult.Output != "echo: hello" || len(info.Env) != 1 {
		t.Fatalf("restored info = %+v", info)
	}
	// The event log is replayed and continues where it left off.
	replay, _, cancel := s.Subscribe(0)
	cancel()
	if len(replay) == 0 || replay[0].Type != EventStatus || replay[0].Status != "running" {
		t.Fatalf("replay = %+v", replay)
	}
	lastSeq := replay[len(replay)-1].Seq

	// The next input resumes the agent's native session with the same env.
	p2, err := m2.Input("keep-me", CreateOptions{}, "again")
	if err != nil {
		t.Fatal(err)
	}
	<-p2.Done()
	if r := <-f.reqs; r.NativeSessionID != "native-1" || r.Env["API_KEY"] != "secret" {
		t.Fatalf("resumed request = %+v", r)
	}
	replay, _, cancel = s.Subscribe(lastSeq)
	cancel()
	if len(replay) == 0 || replay[0].Seq != lastSeq+1 {
		t.Fatalf("seq did not continue: %+v", replay)
	}

	// Deleting removes the files.
	if err := m2.Delete("keep-me"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep-me")); !os.IsNotExist(err) {
		t.Fatalf("session dir not removed: %v", err)
	}
}

func TestRestartDuringInput(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "sessions")
	f := &fakeHarness{block: make(chan struct{})}
	m1 := persistentManager(t, root, dir, f)
	if _, err := m1.Input("busy", CreateOptions{Agent: "fake"}, "long task"); err != nil {
		t.Fatal(err)
	}
	m1.Shutdown() // cancels the running input

	m2 := persistentManager(t, root, dir, f)
	t.Cleanup(m2.Shutdown)
	s, err := m2.Get("busy")
	if err != nil {
		t.Fatal(err)
	}
	if info := s.Info(); info.Status != StatusIdle || info.LastResult == nil || info.LastResult.Status == ResultRunning {
		t.Fatalf("restored info = %+v", info)
	}
}

func TestCrashDuringInputIsMarkedFailed(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "sessions")
	st, err := newStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	// What a crash leaves behind: the input still marked running.
	err = st.save(persisted{ID: "crashed", Agent: "fake", WorkDir: root, PermissionMode: "ask", CreatedAt: now, UpdatedAt: now,
		LastResult: &Result{SessionID: "crashed", Status: ResultRunning, Input: "x", StartedAt: now}})
	if err != nil {
		t.Fatal(err)
	}
	m := persistentManager(t, root, dir, &fakeHarness{})
	t.Cleanup(m.Shutdown)
	s, err := m.Get("crashed")
	if err != nil {
		t.Fatal(err)
	}
	if lr := s.Info().LastResult; lr.Status != ResultFailed || lr.Error != "uniharness restarted" || lr.FinishedAt == nil {
		t.Fatalf("last result = %+v", lr)
	}
}

func TestInvalidPersistedSessionsAreSkipped(t *testing.T) {
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "sessions")
	st, _ := newStore(dir)
	now := time.Now().UTC()
	_ = st.save(persisted{ID: "gone-agent", Agent: "nope", WorkDir: root, PermissionMode: "ask", CreatedAt: now})
	_ = st.save(persisted{ID: "other-workdir", Agent: "fake", WorkDir: "/", PermissionMode: "ask", CreatedAt: now})
	_ = os.MkdirAll(filepath.Join(dir, ".hidden"), 0o700)
	_ = os.MkdirAll(filepath.Join(dir, "no-session-json"), 0o700)

	m := persistentManager(t, root, dir, &fakeHarness{})
	t.Cleanup(m.Shutdown)
	if n := len(m.List()); n != 0 {
		t.Fatalf("restored %d invalid sessions", n)
	}
	// Skipped sessions are left on disk.
	if _, err := os.Stat(filepath.Join(dir, "gone-agent", "session.json")); err != nil {
		t.Fatal(err)
	}
}

func TestPersistedPlanModeRestoresAsAsk(t *testing.T) {
	// "plan" was removed; sessions saved with it are restored in ask mode.
	root, dir := t.TempDir(), filepath.Join(t.TempDir(), "sessions")
	st, _ := newStore(dir)
	now := time.Now().UTC()
	if err := st.save(persisted{ID: "old", Agent: "fake", WorkDir: root, PermissionMode: "plan", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	m := persistentManager(t, root, dir, &fakeHarness{})
	t.Cleanup(m.Shutdown)
	s, err := m.Get("old")
	if err != nil {
		t.Fatal(err)
	}
	if pm := s.Info().PermissionMode; pm != harness.PermissionAsk {
		t.Fatalf("permission_mode = %q, want ask", pm)
	}
}
