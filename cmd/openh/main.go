// Command openh runs the Open Harness server: a session-based HTTP API in
// front of popular coding-agent harnesses (Claude Code, Codex, Antigravity CLI).
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
		addr         = flag.String("addr", "127.0.0.1:7777", "listen address (keep on loopback unless you add TLS)")
		allowBypass  = flag.Bool("allow-bypass", false, `allow sessions with permission_mode "bypass" (agents run tools without approval)`)
		allowStdio   = flag.Bool("allow-mcp-stdio", false, "allow sessions to configure stdio MCP servers (runs arbitrary local commands)")
		maxSessions  = flag.Int("max-sessions", 100, "maximum number of live sessions")
		idleTTL      = flag.Duration("idle-ttl", 24*time.Hour, "close sessions idle for longer than this")
		inputTimeout = flag.Duration("input-timeout", 30*time.Minute, "maximum time a harness may spend on one input")
		rateLimit    = flag.Float64("rate-limit", 20, "requests per second per client IP (0 disables)")
		tokenFile    = flag.String("token-file", "", "file holding the bearer token (default: $OPENH_TOKEN, else ~/.config/openh/token)")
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

	token, err := loadToken(*tokenFile, log)
	if err != nil {
		return err
	}

	reg := harness.NewRegistry(
		&harness.Claude{Path: *claudeBin},
		&harness.Codex{Path: *codexBin},
		&harness.Antigravity{Path: *agyBin},
	)
	for _, h := range reg.List() {
		if bin, err := h.Binary(); err == nil {
			log.Info("harness available", "harness", h.Name(), "binary", bin)
		} else {
			log.Warn("harness not installed", "harness", h.Name())
		}
	}

	mgr, err := session.NewManager(session.Config{
		AllowedRoots: roots, AllowBypass: *allowBypass, AllowMCPStdio: *allowStdio, MaxSessions: *maxSessions,
		IdleTTL: *idleTTL, InputTimeout: *inputTimeout, Logger: log,
	}, reg)
	if err != nil {
		return err
	}
	defer mgr.Shutdown()

	api, err := server.New(mgr, server.Config{Token: token, RateLimit: *rateLimit, Logger: log})
	if err != nil {
		return err
	}

	useTLS := *tlsCert != "" || *tlsKey != ""
	if host, _, err := net.SplitHostPort(*addr); err == nil && !isLoopback(host) && !useTLS {
		// TODO(security): consider refusing to start instead of warning.
		log.Warn("listening on a non-loopback address without TLS; bearer tokens and inputs travel in cleartext", "addr", *addr)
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

// loadToken resolves the API bearer token: $OPENH_TOKEN, then -token-file,
// then ~/.config/openh/token. If none exists, a random token is generated
// and stored with 0600 permissions. The token itself is never logged.
func loadToken(path string, log *slog.Logger) (string, error) {
	if t := strings.TrimSpace(os.Getenv("OPENH_TOKEN")); t != "" {
		if len(t) < 16 {
			return "", errors.New("OPENH_TOKEN must be at least 16 characters")
		}
		return t, nil
	}
	if path == "" {
		dir := os.Getenv("XDG_CONFIG_HOME")
		if dir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			dir = filepath.Join(home, ".config")
		}
		path = filepath.Join(dir, "openh", "token")
	}
	if b, err := os.ReadFile(path); err == nil {
		t := strings.TrimSpace(string(b))
		if len(t) < 16 {
			return "", fmt.Errorf("token in %s must be at least 16 characters", path)
		}
		return t, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	t := hex.EncodeToString(b[:])
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(t+"\n"), 0o600); err != nil {
		return "", err
	}
	log.Warn("generated a new API token", "path", path)
	// TODO(security): for production deployments supply the token via a
	// secret manager (OPENH_TOKEN) instead of a file on disk.
	return t, nil
}
