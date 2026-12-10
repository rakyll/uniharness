// Package server exposes uniharness's session-based HTTP API.
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/rakyll/uniharness/internal/harness"
	"github.com/rakyll/uniharness/internal/session"
)

// Version is reported by the health endpoint.
var Version = "0.1.0-dev"

const maxBodyBytes = 2 << 20 // inputs are capped at 1 MiB; leave headroom for JSON

// Config configures the HTTP server.
type Config struct {
	// DisallowUI turns off the web UI under /ui/.
	DisallowUI bool
	Logger     *slog.Logger
}

// Server is the uniharness HTTP API.
type Server struct {
	mgr     *session.Manager
	log     *slog.Logger
	handler http.Handler
}

// New builds the API handler.
func New(mgr *session.Manager, cfg Config) (*Server, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	s := &Server{mgr: mgr, log: cfg.Logger}

	api := http.NewServeMux()
	api.HandleFunc("GET /v1/agents", s.listAgents)
	api.HandleFunc("POST /v1/sessions", s.sendInput)
	api.HandleFunc("GET /v1/sessions/{id}", s.getSession)
	api.HandleFunc("DELETE /v1/sessions/{id}", s.deleteSession)
	api.HandleFunc("POST /v1/sessions/{id}", s.sendInput)
	api.HandleFunc("POST /v1/sessions/{id}/cancel", s.cancelInput)
	api.HandleFunc("POST /v1/sessions/{id}/compactions", s.compact)
	api.HandleFunc("POST /v1/sessions/{id}/permission", s.answerPermission)
	api.HandleFunc("GET /v1/sessions/{id}/events", s.streamEvents)

	root := http.NewServeMux()
	root.HandleFunc("GET /healthz", s.health)
	root.Handle("/v1/", api)
	if !cfg.DisallowUI {
		root.Handle("GET /ui/", uiHandler())
		root.Handle("GET /ui", http.RedirectHandler("/ui/", http.StatusFound))
	}
	root.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "not found")
	})

	s.handler = s.recoverer(s.logRequests(securityHeaders(localOnly(jsonErrors(root)))))
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.handler.ServeHTTP(w, r) }

// ---- handlers ---------------------------------------------------------------

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": Version, "workdir": s.mgr.WorkDir()})
}

type agentInfo struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Available   bool   `json:"available"`
	Binary      string `json:"binary,omitempty"`
}

func (s *Server) listAgents(w http.ResponseWriter, r *http.Request) {
	var out []agentInfo
	for _, h := range s.mgr.Registry().List() {
		hi := agentInfo{Name: h.Name(), DisplayName: h.DisplayName()}
		if bin, err := h.Binary(); err == nil {
			hi.Available, hi.Binary = true, bin
		}
		out = append(out, hi)
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request) {
	sess, err := s.mgr.Get(r.PathValue("id"))
	if err != nil {
		s.writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sess.Info())
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.Delete(r.PathValue("id")); err != nil {
		s.writeSessionError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// inputRequest sends an input to a session. The session is created on its
// first input, from the configuration fields; on later inputs those fields
// may be omitted, and must match the session if present.
type inputRequest struct {
	Input string `json:"input"`
	// Mode selects how the response is delivered:
	//   "default"    (or empty) block until the harness is done and return the result
	//   "background" return 202 immediately; poll the session or watch /events
	//   "stream"     respond with a Server-Sent Events stream until the harness is done
	Mode string `json:"mode"`

	Agent          string                       `json:"agent"`
	Model          string                       `json:"model"`
	PermissionMode string                       `json:"permission_mode"`
	MCPServers     map[string]harness.MCPServer `json:"mcp_servers"`
	Env            map[string]string            `json:"env"`
}

// sendInput handles POST /v1/sessions (new session with a generated id) and
// POST /v1/sessions/{id} (existing session, or a new one with that id).
func (s *Server) sendInput(w http.ResponseWriter, r *http.Request) {
	var req inputRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	switch req.Mode {
	case "", "default", "background", "stream":
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", `mode must be "default", "background" or "stream"`)
		return
	}
	p, err := s.mgr.Input(r.PathValue("id"), session.CreateOptions{
		Agent: req.Agent, Model: req.Model,
		PermissionMode: req.PermissionMode, MCPServers: req.MCPServers, Env: req.Env,
	}, req.Input)
	if err != nil {
		s.writeSessionError(w, err)
		return
	}
	sess := p.Session()
	w.Header().Set("Location", "/v1/sessions/"+sess.ID())
	switch req.Mode {
	case "background":
		writeJSON(w, http.StatusAccepted, p.Result())
	case "stream":
		s.streamInput(w, r, sess, p)
	default:
		select {
		case <-p.Done():
		case <-r.Context().Done():
			// Client went away; the harness keeps going. The outcome shows up
			// as last_result on the session and in /events.
			return
		}
		writeJSON(w, http.StatusOK, p.Result())
	}
}

func (s *Server) cancelInput(w http.ResponseWriter, r *http.Request) {
	if err := s.mgr.Cancel(r.PathValue("id")); err != nil {
		s.writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "canceling"})
}

// compaction is the outcome of a compaction.
type compaction struct {
	SessionID  string               `json:"session_id"`
	Status     session.ResultStatus `json:"status"`
	Usage      *harness.Usage       `json:"usage,omitempty"`
	Error      string               `json:"error,omitempty"`
	StartedAt  time.Time            `json:"started_at"`
	FinishedAt *time.Time           `json:"finished_at,omitempty"`
}

// compact asks the session's agent to compact its conversation and waits
// until it is done.
func (s *Server) compact(w http.ResponseWriter, r *http.Request) {
	p, err := s.mgr.Compact(r.PathValue("id"))
	if err != nil {
		s.writeSessionError(w, err)
		return
	}
	select {
	case <-p.Done():
	case <-r.Context().Done():
		return // the client went away; the agent keeps going
	}
	res := p.Result()
	if res.Usage != nil && *res.Usage == (harness.Usage{}) {
		res.Usage = nil // the agent reported none
	}
	if res.Status == session.ResultFailed && res.Output != "" {
		res.Error = res.Output // what the agent said went wrong
	}
	writeJSON(w, http.StatusOK, compaction{SessionID: res.SessionID, Status: res.Status, Usage: res.Usage,
		Error: res.Error, StartedAt: res.StartedAt, FinishedAt: res.FinishedAt})
}

type permissionRequest struct {
	ID       string `json:"id"`
	Decision string `json:"decision"` // "allow" or "deny"
	Message  string `json:"message"`  // optional; shown to the agent on deny
}

// answerPermission approves or denies a pending permission request of a
// session in permission_mode "ask".
func (s *Server) answerPermission(w http.ResponseWriter, r *http.Request) {
	var req permissionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Decision != "allow" && req.Decision != "deny" {
		writeError(w, http.StatusBadRequest, "invalid_request", `decision must be "allow" or "deny"`)
		return
	}
	if req.ID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "id is required")
		return
	}
	if err := s.mgr.Respond(r.PathValue("id"), req.ID, req.Decision == "allow", req.Message); err != nil {
		s.writeSessionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": req.ID, "decision": req.Decision})
}

// ---- SSE ----------------------------------------------------------------------

// streamEvents streams the session's event log as Server-Sent Events.
// Resume with ?since=SEQ or the standard Last-Event-ID header.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	sess, err := s.mgr.Get(r.PathValue("id"))
	if err != nil {
		s.writeSessionError(w, err)
		return
	}
	after := int64(0)
	if v := r.URL.Query().Get("since"); v != "" {
		after, err = strconv.ParseInt(v, 10, 64)
	} else if v := r.Header.Get("Last-Event-ID"); v != "" {
		after, err = strconv.ParseInt(v, 10, 64)
	}
	if err != nil || after < 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "since must be a non-negative integer")
		return
	}
	s.sse(w, r, sess, after, func(ev session.StreamEvent) (send, stop bool) { return true, false })
}

// streamInput streams the events caused by one input, from the moment it was
// accepted until the harness is done with it. A session handles one input
// at a time, so every event in that range belongs to this input.
func (s *Server) streamInput(w http.ResponseWriter, r *http.Request, sess *session.Session, p *session.Pending) {
	s.sse(w, r, sess, p.FirstSeq()-1, func(ev session.StreamEvent) (send, stop bool) {
		if ev.Type != session.EventStatus {
			return true, false
		}
		switch ev.Status {
		case string(session.ResultCompleted), string(session.ResultFailed), string(session.ResultCanceled), string(session.StatusClosed):
			return true, true
		}
		return true, false
	})
}

func (s *Server) sse(w http.ResponseWriter, r *http.Request, sess *session.Session, after int64,
	filter func(session.StreamEvent) (send, stop bool)) {
	rc := http.NewResponseController(w)
	replay, ch, cancel := sess.Subscribe(after)
	defer cancel()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	write := func(ev session.StreamEvent) (stop bool, err error) {
		send, stop := filter(ev)
		if !send {
			return stop, nil
		}
		data, err := json.Marshal(ev)
		if err != nil {
			return true, err
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.Seq, ev.Type, data); err != nil {
			return true, err
		}
		return stop, rc.Flush()
	}

	for _, ev := range replay {
		if stop, err := write(ev); stop || err != nil {
			return
		}
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			if rc.Flush() != nil {
				return
			}
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if stop, err := write(ev); stop || err != nil {
				return
			}
		}
	}
}

// ---- helpers -----------------------------------------------------------------

type apiError struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	var e apiError
	e.Error.Code, e.Error.Message = code, msg
	writeJSON(w, status, e)
}

func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "request body too large")
			return false
		}
		if field, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "unknown field "+field)
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must be a valid JSON object")
		return false
	}
	if dec.More() {
		writeError(w, http.StatusBadRequest, "invalid_json", "request body must contain a single JSON object")
		return false
	}
	return true
}

func (s *Server) writeSessionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, session.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "session not found")
	case errors.Is(err, session.ErrNoPermission):
		writeError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, session.ErrBusy):
		writeError(w, http.StatusConflict, "busy", err.Error())
	case errors.Is(err, session.ErrClosed):
		writeError(w, http.StatusGone, "closed", err.Error())
	case errors.Is(err, session.ErrNotRunning):
		writeError(w, http.StatusConflict, "not_running", err.Error())
	case errors.Is(err, session.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", strings.TrimPrefix(err.Error(), "conflict: "))
	case errors.Is(err, session.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	default:
		s.log.Error("unexpected error", "err", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}
