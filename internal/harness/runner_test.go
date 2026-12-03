//go:build unix

package harness

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunCommandStreamsAndParses(t *testing.T) {
	script := `echo 'not json'; echo '{"type":"thread.started","thread_id":"t1"}'; ` +
		`echo '{"type":"item.completed","item":{"type":"agent_message","text":"hello"}}'; ` +
		`echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":2}}'`
	var got []Event
	res, err := runCommand(context.Background(), command{bin: "/bin/sh", args: []string{"-c", script}, dir: t.TempDir()},
		&codexParser{}, func(e Event) { got = append(got, e) })
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "hello" || res.NativeSessionID != "t1" || len(got) != 3 {
		t.Fatalf("res=%+v events=%d", res, len(got))
	}
}

func TestRunCommandExitError(t *testing.T) {
	_, err := runCommand(context.Background(), command{bin: "/bin/sh", args: []string{"-c", "echo 'not logged in' >&2; exit 3"}},
		&codexParser{}, func(Event) {})
	if err == nil || !strings.Contains(err.Error(), "not logged in") || !strings.Contains(err.Error(), "code 3") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunCommandCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := runCommand(ctx, command{bin: "/bin/sh", args: []string{"-c", "sleep 30"}}, &codexParser{}, func(Event) {})
	if err == nil {
		t.Fatal("expected error")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("cancel did not interrupt the process promptly")
	}
}

func TestRunCommandEnv(t *testing.T) {
	t.Setenv("OPENH_TEST_SERVER_VAR", "server")
	script := `printf '{"type":"item.completed","item":{"type":"agent_message","text":"%s %s"}}\n' "$OPENH_TEST_SERVER_VAR" "$OPENH_TEST_SESSION_VAR"`
	res, err := runCommand(context.Background(), command{bin: "/bin/sh", args: []string{"-c", script},
		env: map[string]string{"OPENH_TEST_SERVER_VAR": "overridden", "OPENH_TEST_SESSION_VAR": "session"}},
		&codexParser{}, func(Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "overridden session" {
		t.Fatalf("text = %q", res.Text)
	}
}
