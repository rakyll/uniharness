// Command uniharness runs the uniharness server: a session-based HTTP API in
// front of popular coding agents (Claude Code, Codex, Antigravity).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rakyll/uniharness/internal/harness"
	"github.com/rakyll/uniharness/internal/server"
	"github.com/rakyll/uniharness/internal/session"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "uniharness:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		addr             = flag.String("addr", "127.0.0.1:7777", "listen address; the API has no authentication, so keep it on loopback")
		allowAgents      = flag.String("allow-agents", "", `comma-separated agents sessions may use, e.g. "claude,codex" (default: all agents)`)
		allowBypass      = flag.Bool("allow-bypass", false, `allow sessions with permission_mode "bypass" (agents run tools without approval)`)
		allowStdio       = flag.Bool("allow-mcp-stdio", false, "allow sessions to configure stdio MCP servers (runs arbitrary local commands)")
		agentIdleTimeout = flag.Duration("agent-idle-timeout", 10*time.Minute, "stop a session's agent process after it has been idle this long (it restarts on the next input)")
		inputTimeout     = flag.Duration("input-timeout", 30*time.Minute, "maximum time an agent may spend on one input")
		configDir        = flag.String("config-dir", "", `directory where uniharness keeps its files, such as sessions (default "~/.uniharness"; "none" keeps everything in memory)`)
		tlsCert          = flag.String("tls-cert", "", "TLS certificate file")
		tlsKey           = flag.String("tls-key", "", "TLS key file")
		claudeBin        = flag.String("claude-bin", "", "path to the claude binary (default: PATH lookup)")
		codexBin         = flag.String("codex-bin", "", "path to the codex binary (default: PATH lookup)")
		agyBin           = flag.String("agy-bin", "", "path to the agy binary (default: PATH lookup)")
		workDir          = flag.String("workdir", "", "directory the agents work in (default: current directory)")
		disallowUI       = flag.Bool("disallow-ui", false, "do not serve the web UI under /ui/")
	)
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	agents, err := allowedAgents(*allowAgents,
		&harness.Claude{Path: *claudeBin},
		&harness.Codex{Path: *codexBin},
		&harness.Antigravity{Path: *agyBin},
	)
	if err != nil {
		return err
	}
	reg := harness.NewRegistry(agents...)
	for _, h := range reg.List() {
		if bin, err := h.Binary(); err == nil {
			log.Info("agent available", "agent", h.Name(), "binary", bin)
		} else {
			log.Warn("agent not installed", "agent", h.Name())
		}
	}

	if *configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("finding the config directory: %w (set -config-dir)", err)
		}
		*configDir = filepath.Join(home, ".uniharness")
	}
	sessionsDir := "" // in memory
	if *configDir != "none" {
		sessionsDir = filepath.Join(*configDir, "sessions")
	}

	mgr, err := session.NewManager(session.Config{
		WorkDir: *workDir, AllowBypass: *allowBypass, AllowMCPStdio: *allowStdio,
		AgentIdleTimeout: *agentIdleTimeout, InputTimeout: *inputTimeout, SessionsDir: sessionsDir, Logger: log,
	}, reg)
	if err != nil {
		return err
	}
	defer mgr.Shutdown()

	api, err := server.New(mgr, server.Config{DisallowUI: *disallowUI, Logger: log})
	if err != nil {
		return err
	}

	useTLS := *tlsCert != "" || *tlsKey != ""
	if host, _, err := net.SplitHostPort(*addr); err == nil && !isLoopback(host) {
		// TODO(security): consider refusing to start instead of warning.
		log.Warn("listening on a non-loopback address: the API has no authentication, so anyone who can reach it can run agents on this machine", "addr", *addr)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           api,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		IdleTimeout:       120 * time.Second,
		// WriteTimeout is intentionally unset: inputs sent in "default" mode and SSE
		// streams can legitimately last as long as -input-timeout.
		MaxHeaderBytes: 64 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() {
		log.Info("uniharness listening", "addr", *addr, "tls", useTLS, "workdir", mgr.WorkDir(), "version", server.Version)
		if !*disallowUI {
			log.Info("web UI", "url", uiURL(*addr, useTLS))
		}
		if useTLS {
			errc <- srv.ListenAndServeTLS(*tlsCert, *tlsKey)
		} else {
			errc <- srv.ListenAndServe()
		}
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("shutting down")
		mgr.Shutdown() // cancel in-flight inputs so streaming handlers return
		shCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = srv.Shutdown(shCtx)
	}
	return nil
}

// allowedAgents returns the agents selected by the -allow-agents value: a
// comma-separated list of agent names. An empty value selects all of them.
func allowedAgents(allow string, all ...harness.Harness) ([]harness.Harness, error) {
	if strings.TrimSpace(allow) == "" {
		return all, nil
	}
	var names []string
	selected := map[string]bool{}
	for _, name := range strings.Split(allow, ",") {
		selected[strings.TrimSpace(name)] = true
	}
	var out []harness.Harness
	for _, h := range all {
		names = append(names, h.Name())
		if selected[h.Name()] {
			out = append(out, h)
			delete(selected, h.Name())
		}
	}
	for name := range selected {
		return nil, fmt.Errorf("-allow-agents: unknown agent %q (want a comma-separated list of %s)", name, strings.Join(names, ", "))
	}
	return out, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// uiURL returns the address of the web UI for a listen address. A missing or
// unspecified host (":7777", "0.0.0.0:7777") is shown as 127.0.0.1.
func uiURL(addr string, useTLS bool) string {
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return scheme + "://" + addr + "/ui"
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return scheme + "://" + net.JoinHostPort(host, port) + "/ui"
}
