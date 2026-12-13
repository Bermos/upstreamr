// Package api serves the dashboard REST API, SSE stream, GitHub sign-in and
// webhooks.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/config"
	"github.com/Bermos/upstreamr/internal/creds"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store"
	"github.com/Bermos/upstreamr/internal/tracker"
)

// Extension lets later subsystems (actions, inbox, MCP) add routes.
type Extension interface {
	Routes(mux *http.ServeMux, s *Server)
}

// Server holds handler dependencies.
type Server struct {
	Store   store.Store
	Cfg     *config.Config
	Box     *secrets.Box
	Creds   *creds.Provider
	Tracker *tracker.Tracker
	Bus     *bus.Bus
	Log     *slog.Logger
	Web     fs.FS
	Ext     []Extension
}

// Handler builds the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok\n")) })

	// sign-in
	mux.HandleFunc("GET /auth/github/login", s.handleLogin)
	mux.HandleFunc("GET /auth/github/callback", s.handleCallback)
	mux.HandleFunc("POST /auth/logout", s.handleLogout)
	mux.HandleFunc("POST /auth/dev-login", s.handleDevLogin)

	// webhooks
	mux.HandleFunc("POST /hooks/github", s.handleGitHubWebhook)

	// dashboard API
	mux.Handle("GET /api/me", s.authed(s.handleMe))
	mux.Handle("GET /api/overview", s.authed(s.handleOverview))
	mux.Handle("GET /api/items", s.authed(s.handleListItems))
	mux.Handle("GET /api/items/{id}", s.authed(s.handleGetItem))
	mux.Handle("PATCH /api/items/{id}", s.authed(s.handlePatchItem))
	mux.Handle("POST /api/items", s.authed(s.handleCreateItem))
	mux.Handle("POST /api/items/{id}/notes", s.authed(s.handleAddNote))
	mux.Handle("POST /api/items/{id}/links", s.authed(s.handleLinkItems))
	mux.Handle("DELETE /api/items/{id}/links", s.authed(s.handleUnlinkItems))
	mux.Handle("POST /api/items/{id}/suggestion", s.authed(s.handleSuggestion))
	mux.Handle("GET /api/items/{id}/diff", s.authed(s.handleDiff))
	mux.Handle("GET /api/items/{id}/range-diff", s.authed(s.handleRangeDiff))
	mux.Handle("POST /api/landings/{id}/move", s.authed(s.handleMoveLanding))
	mux.Handle("POST /api/landings/{id}/split", s.authed(s.handleSplitLanding))
	mux.Handle("POST /api/feedback/{id}", s.authed(s.handleFeedbackState))
	mux.Handle("GET /api/events", s.authed(s.handleEvents))
	mux.Handle("GET /api/stream", s.authed(s.handleStream))
	mux.Handle("GET /api/repos", s.authed(s.handleListRepos))
	mux.Handle("POST /api/repos", s.authed(s.handleAddRepo))
	mux.Handle("DELETE /api/repos/{id}", s.authed(s.handleDeleteRepo))
	mux.Handle("GET /api/targets", s.authed(s.handleListTargets))
	mux.Handle("POST /api/targets", s.authed(s.handleSaveTarget))
	mux.Handle("DELETE /api/targets/{id}", s.authed(s.handleDeleteTarget))
	mux.Handle("GET /api/settings", s.authed(s.handleGetSettings))
	mux.Handle("PUT /api/settings", s.authed(s.handlePutSettings))
	mux.Handle("GET /api/settings/export", s.authed(s.handleExportSettings))
	mux.Handle("POST /api/sync", s.authed(s.handleSync))

	for _, e := range s.Ext {
		e.Routes(mux, s)
	}
	if s.Web != nil {
		mux.Handle("/", SPA(s.Web))
	}
	return s.securityHeaders(mux)
}

func (s *Server) securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/mcp") && !strings.HasPrefix(r.URL.Path, "/oauth") {
			w.Header().Set("X-Frame-Options", "DENY")
		}
		h.ServeHTTP(w, r)
	})
}

// ---- context ----

type ctxKey int

const principalKey ctxKey = 1

// Principal is the signed-in human.
type Principal struct {
	User      *domain.User
	Workspace *domain.Workspace
	Role      string
	Device    string
}

// P returns the principal of an authenticated request.
func P(r *http.Request) *Principal {
	p, _ := r.Context().Value(principalKey).(*Principal)
	return p
}

// authed wraps a handler with session authentication and CSRF protection.
func (s *Server) authed(fn http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := s.principal(r)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "sign in required")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			// CSRF: require a custom header that cross-site forms can't set
			if r.Header.Get("X-Requested-With") != "upstreamr" {
				writeErr(w, http.StatusForbidden, "missing X-Requested-With header")
				return
			}
		}
		fn(w, r.WithContext(context.WithValue(r.Context(), principalKey, p)))
	})
}

// Principal resolves the session cookie (exported for extensions).
func (s *Server) Principal(r *http.Request) (*Principal, error) { return s.principal(r) }

func (s *Server) principal(r *http.Request) (*Principal, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, err
	}
	sess, err := s.Store.Users().GetSession(r.Context(), secrets.Hash(c.Value))
	if err != nil {
		return nil, err
	}
	if time.Now().After(sess.ExpiresAt) {
		return nil, errors.New("session expired")
	}
	u, err := s.Store.Users().Get(r.Context(), sess.UserID)
	if err != nil {
		return nil, err
	}
	ms, err := s.Store.Workspaces().MemberOf(r.Context(), u.ID)
	if err != nil || len(ms) == 0 {
		return nil, errors.New("not a member of any workspace")
	}
	ws, err := s.Store.Workspaces().Get(r.Context(), ms[0].WorkspaceID)
	if err != nil {
		return nil, err
	}
	return &Principal{User: u, Workspace: ws, Role: ms[0].Role, Device: sess.Device}, nil
}

// ---- helpers ----

// WriteJSON writes v as JSON.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSON(w http.ResponseWriter, v any) { WriteJSON(w, http.StatusOK, v) }

func writeErr(w http.ResponseWriter, status int, msg string) {
	WriteJSON(w, status, map[string]string{"error": msg})
}

// WriteErr maps errors to HTTP status codes.
func WriteErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, tracker.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, creds.ErrNoToken):
		writeErr(w, http.StatusPreconditionFailed, err.Error())
	default:
		var ue interface{ UserError() string }
		if errors.As(err, &ue) {
			writeErr(w, http.StatusBadRequest, ue.UserError())
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

// ReadJSON decodes a request body (max 1 MiB).
func ReadJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err := dec.Decode(v); err != nil {
		return errors.Join(tracker.ErrInvalid, err)
	}
	return nil
}

func qint(r *http.Request, key string, def int) int {
	if v, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil {
		return v
	}
	return def
}

// Authed wraps a handler with session authentication (for extensions).
func (s *Server) Authed(fn http.HandlerFunc) http.Handler { return s.authed(fn) }

// By names the signed-in user for audit entries.
func By(r *http.Request) string { return by(r) }

// QInt reads an integer query parameter.
func QInt(r *http.Request, key string, def int) int { return qint(r, key, def) }
