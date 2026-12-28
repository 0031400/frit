// Package web serves the JWT-authenticated REST API, SSE stream, and embedded
// React Vite UI for both frit server and client instances.
package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strings"
	"time"

	"frit/internal/client"
	"frit/internal/config"
	"frit/internal/server"
)

// Server wraps an http.Server serving either server-mode or client-mode APIs + SPA.
type Server struct {
	cfg    config.Web
	mode   string
	log    *slog.Logger
	signer *jwtSigner

	srv *server.Server
	cli *client.Client
}

// NewForServer creates a Web UI & API server attached to a frit Server.
func NewForServer(cfg config.Web, srv *server.Server, logger *slog.Logger) *Server {
	return &Server{
		cfg:    cfg,
		mode:   "server",
		log:    logger.With("component", "web"),
		signer: newJWTSigner(cfg.JWTSecret),
		srv:    srv,
	}
}

// NewForClient creates a Web UI & API server attached to a frit Client.
func NewForClient(cfg config.Web, cli *client.Client, logger *slog.Logger) *Server {
	return &Server{
		cfg:    cfg,
		mode:   "client",
		log:    logger.With("component", "web"),
		signer: newJWTSigner(cfg.JWTSecret),
		cli:    cli,
	}
}

// Handler builds the HTTP handler (exported for unit/e2e tests).
func (w *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Public endpoints
	mux.HandleFunc("GET /api/info", w.handleInfo)
	mux.HandleFunc("POST /api/auth/login", w.handleLogin)

	// Authenticated endpoints
	mux.HandleFunc("GET /api/auth/me", w.requireAuth(w.handleMe))
	mux.HandleFunc("GET /api/events", w.requireAuth(w.handleSSE))

	if w.mode == "server" {
		mux.HandleFunc("GET /api/server/status", w.requireAuth(w.handleServerStatus))
		mux.HandleFunc("DELETE /api/server/sessions/{id}", w.requireAuth(w.handleKickSession))
	} else {
		mux.HandleFunc("GET /api/client/status", w.requireAuth(w.handleClientStatus))
		mux.HandleFunc("POST /api/client/servers", w.requireAuth(w.handleAddServer))
		mux.HandleFunc("PATCH /api/client/servers/{serverId}", w.requireAuth(w.handleUpdateServer))
		mux.HandleFunc("DELETE /api/client/servers/{serverId}", w.requireAuth(w.handleRemoveServer))
		mux.HandleFunc("POST /api/client/servers/{serverId}/tunnels", w.requireAuth(w.handleAddTunnel))
		mux.HandleFunc("PATCH /api/client/servers/{serverId}/tunnels/{id}", w.requireAuth(w.handleUpdateTunnel))
		mux.HandleFunc("DELETE /api/client/servers/{serverId}/tunnels/{id}", w.requireAuth(w.handleRemoveTunnel))
	}

	// Embedded React SPA
	mux.Handle("/", spaHandler(distFS()))
	return mux
}

// Run listens on cfg.Listen and serves until ctx is cancelled.
func (w *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", w.cfg.Listen)
	if err != nil {
		return fmt.Errorf("web listen %s: %w", w.cfg.Listen, err)
	}
	httpSrv := &http.Server{
		Handler:           w.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	w.log.Info("web ui listening", "addr", "http://"+ln.Addr().String(), "mode", w.mode)

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutCtx); err != nil {
			_ = httpSrv.Close()
		}
		return nil
	case err := <-errCh:
		return err
	}
}

// -- Auth ------------------------------------------------------------------

func (w *Server) handleInfo(rw http.ResponseWriter, r *http.Request) {
	writeJSON(rw, http.StatusOK, map[string]any{
		"mode":         w.mode,
		"authRequired": true,
	})
}

func (w *Server) handleLogin(rw http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(rw, http.StatusBadRequest, "invalid json body")
		return
	}
	userOK := subtle.ConstantTimeCompare([]byte(body.Username), []byte(w.cfg.Username)) == 1
	passOK := subtle.ConstantTimeCompare([]byte(body.Password), []byte(w.cfg.Password)) == 1
	if !userOK || !passOK {
		writeError(rw, http.StatusUnauthorized, "invalid username or password")
		return
	}
	token, exp, err := w.signer.sign(body.Username, w.mode, time.Now())
	if err != nil {
		writeError(rw, http.StatusInternalServerError, "failed to issue token")
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{
		"token":     token,
		"expiresAt": exp,
		"username":  body.Username,
		"mode":      w.mode,
	})
}

func (w *Server) handleMe(rw http.ResponseWriter, r *http.Request, claims *Claims) {
	writeJSON(rw, http.StatusOK, map[string]any{
		"username": claims.Sub,
		"mode":     claims.Mode,
		"exp":      claims.Exp,
	})
}

type authedHandler func(http.ResponseWriter, *http.Request, *Claims)

func (w *Server) requireAuth(next authedHandler) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		token := extractBearer(r)
		if token == "" {
			// EventSource in browsers cannot send custom Authorization headers.
			token = r.URL.Query().Get("token")
		}
		if token == "" {
			writeError(rw, http.StatusUnauthorized, "missing authorization token")
			return
		}
		claims, err := w.signer.verify(token, w.mode, time.Now())
		if err != nil {
			writeError(rw, http.StatusUnauthorized, "invalid or expired token")
			return
		}
		next(rw, r, claims)
	}
}

func extractBearer(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(auth) > len(prefix) && strings.EqualFold(auth[:len(prefix)], prefix) {
		return strings.TrimSpace(auth[len(prefix):])
	}
	return ""
}

// -- Server mode API -------------------------------------------------------

func (w *Server) handleServerStatus(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	writeJSON(rw, http.StatusOK, w.srv.Snapshot())
}

func (w *Server) handleKickSession(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	id := r.PathValue("id")
	if id == "" {
		writeError(rw, http.StatusBadRequest, "missing session id")
		return
	}
	if !w.srv.KickSession(id) {
		writeError(rw, http.StatusNotFound, "session not found")
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// -- Client mode API -------------------------------------------------------

func (w *Server) handleClientStatus(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	writeJSON(rw, http.StatusOK, w.cli.Snapshot())
}

func (w *Server) handleAddServer(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	var in client.ServerInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(rw, http.StatusBadRequest, "invalid json body")
		return
	}
	view, err := w.cli.AddServer(in)
	if err != nil {
		writeError(rw, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(rw, http.StatusCreated, view)
}

func (w *Server) handleUpdateServer(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	serverID := r.PathValue("serverId")
	var in client.ServerInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(rw, http.StatusBadRequest, "invalid json body")
		return
	}
	view, err := w.cli.UpdateServer(serverID, in)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(rw, status, err.Error())
		return
	}
	writeJSON(rw, http.StatusOK, view)
}

func (w *Server) handleRemoveServer(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	serverID := r.PathValue("serverId")
	if err := w.cli.RemoveServer(serverID); err != nil {
		writeError(rw, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "id": serverID})
}

func (w *Server) handleAddTunnel(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	serverID := r.PathValue("serverId")
	var in client.TunnelInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(rw, http.StatusBadRequest, "invalid json body")
		return
	}
	view, err := w.cli.AddTunnel(serverID, in)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(rw, status, err.Error())
		return
	}
	writeJSON(rw, http.StatusCreated, view)
}

func (w *Server) handleUpdateTunnel(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	serverID := r.PathValue("serverId")
	id := r.PathValue("id")
	var in client.TunnelInput
	if err := decodeJSON(r, &in); err != nil {
		writeError(rw, http.StatusBadRequest, "invalid json body")
		return
	}
	view, err := w.cli.UpdateTunnel(serverID, id, in)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "not found") {
			status = http.StatusNotFound
		}
		writeError(rw, status, err.Error())
		return
	}
	writeJSON(rw, http.StatusOK, view)
}

func (w *Server) handleRemoveTunnel(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	serverID := r.PathValue("serverId")
	id := r.PathValue("id")
	if err := w.cli.RemoveTunnel(serverID, id); err != nil {
		writeError(rw, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "id": id})
}

// -- SSE live updates ------------------------------------------------------

func (w *Server) handleSSE(rw http.ResponseWriter, r *http.Request, _ *Claims) {
	flusher, ok := rw.(http.Flusher)
	if !ok {
		writeError(rw, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	rw.Header().Set("Content-Type", "text/event-stream")
	rw.Header().Set("Cache-Control", "no-cache")
	rw.Header().Set("Connection", "keep-alive")

	var (
		subCh  <-chan struct{}
		unsub  func()
		encode func() ([]byte, error)
	)
	if w.mode == "server" {
		subCh, unsub = w.srv.Subscribe()
		encode = func() ([]byte, error) { return json.Marshal(w.srv.Snapshot()) }
	} else {
		subCh, unsub = w.cli.Subscribe()
		encode = func() ([]byte, error) { return json.Marshal(w.cli.Snapshot()) }
	}
	defer unsub()

	sendSnapshot := func() error {
		data, err := encode()
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(rw, "event: status\ndata: %s\n\n", data); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	if err := sendSnapshot(); err != nil {
		return
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-subCh:
			if err := sendSnapshot(); err != nil {
				return
			}
		case <-ticker.C:
			if err := sendSnapshot(); err != nil {
				return
			}
		}
	}
}

// -- SPA & JSON helpers ----------------------------------------------------

func spaHandler(staticFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(staticFS))
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(rw, http.StatusNotFound, "api endpoint not found")
			return
		}
		clean := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if clean == "" || clean == "." {
			clean = "index.html"
		}
		if f, err := staticFS.Open(clean); err == nil {
			_ = f.Close()
			fileServer.ServeHTTP(rw, r)
			return
		}
		// Fallback to index.html for client-side routing.
		data, err := fs.ReadFile(staticFS, "index.html")
		if err != nil {
			http.NotFound(rw, r)
			return
		}
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = rw.Write(data)
	})
}

func decodeJSON(r *http.Request, out any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(out)
}

func writeJSON(rw http.ResponseWriter, status int, v any) {
	rw.Header().Set("Content-Type", "application/json; charset=utf-8")
	rw.WriteHeader(status)
	_ = json.NewEncoder(rw).Encode(v)
}

func writeError(rw http.ResponseWriter, status int, msg string) {
	writeJSON(rw, status, map[string]string{"error": msg})
}
