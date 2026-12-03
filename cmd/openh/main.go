// Command openh runs the Open Harness server: a session-based HTTP API in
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

	"github.com/rakyll/openh/internal/harness"
	"github.com/rakyll/openh/internal/server"
	"github.com/rakyll/openh/internal/session"
)

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "openh:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		addr         = flag.String("addr", "127.0.0.1:7777", "listen address; the API has no authentication, so keep it on loopback")
		allowBypass  = flag.Bool("allow-bypass", false, `allow sessions with permission_mode "bypass" (agents run tools without approval)`)
		allowStdio   = flag.Bool("allow-mcp-stdio", false, "allow sessions to configure stdio MCP servers (runs arbitrary local commands)")
		maxSessions  = flag.Int("max-sessions", 100, "maximum number of live sessions")
		idleTTL      = flag.Duration("idle-ttl", 24*time.Hour, "close sessions idle for longer than this")
		procIdleTTL  = flag.Duration("process-idle-ttl", 10*time.Minute, "stop a session's agent process after it has been idle this long (it restarts on the next input)")
		inputTimeout = flag.Duration("input-timeout", 30*time.Minute, "maximum time an agent may spend on one input")
		sessionsDir  = flag.String("sessions-dir", "", `directory where sessions are stored (default "~/.openh/sessions"; "none" keeps them in memory)`)
		rateLimit    = flag.Float64("rate-limit", 20, "requests per second per client IP (0 disables)")
		tlsCert      = flag.String("tls-cert", "", "TLS certificate file")
		tlsKey       = flag.String("tls-key", "", "TLS key file")
		claudeBin    = flag.String("claude-bin", "", "path to the claude binary (default: PATH lookup)")
		codexBin     = flag.String("codex-bin", "", "path to the codex binary (default: PATH lookup)")
		agyBin       = flag.String("agy-bin", "", "path to the agy binary (default: PATH lookup)")
		roots        stringList
	)
	flag.Var(&roots, "root", "directory sessions may use as workdir (repeatable; default: current directory)")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	if len(roots) == 0 {
		wd, err := os.Getwd()
		if err != nil {
			return err
		}
		roots = append(roots, wd)
	}

	reg := harness.NewRegistry(
		&harness.Claude{Path: *claudeBin},
		&harness.Codex{Path: *codexBin},
		&harness.Antigravity{Path: *agyBin},
	)
	for _, h := range reg.List() {
		if bin, err := h.Binary(); err == nil {
			log.Info("agent available", "agent", h.Name(), "binary", bin)
		} else {
			log.Warn("agent not installed", "agent", h.Name())
		}
	}

	switch *sessionsDir {
	case "":
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("finding the sessions directory: %w (set -sessions-dir)", err)
		}
		*sessionsDir = filepath.Join(home, ".openh", "sessions")
	case "none":
		*sessionsDir = ""
	}

	mgr, err := session.NewManager(session.Config{
		AllowedRoots: roots, AllowBypass: *allowBypass, AllowMCPStdio: *allowStdio, MaxSessions: *maxSessions,
		IdleTTL: *idleTTL, ProcessIdleTTL: *procIdleTTL, InputTimeout: *inputTimeout, SessionsDir: *sessionsDir, Logger: log,
	}, reg)
	if err != nil {
		return err
	}
	defer mgr.Shutdown()

	api, err := server.New(mgr, server.Config{RateLimit: *rateLimit, Logger: log})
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
		log.Info("openh listening", "addr", *addr, "tls", useTLS, "roots", mgr.AllowedRoots(), "version", server.Version)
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

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
