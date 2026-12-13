// Package app wires upstreamr's components together.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Bermos/upstreamr/internal/actions"
	"github.com/Bermos/upstreamr/internal/agentapi"
	"github.com/Bermos/upstreamr/internal/api"
	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/config"
	"github.com/Bermos/upstreamr/internal/creds"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/gitcache"
	"github.com/Bermos/upstreamr/internal/inbox"
	"github.com/Bermos/upstreamr/internal/mcpserver"
	"github.com/Bermos/upstreamr/internal/opsapi"
	"github.com/Bermos/upstreamr/internal/reconcile"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store"
	"github.com/Bermos/upstreamr/internal/store/sqlite"
	"github.com/Bermos/upstreamr/internal/tracker"
	"github.com/Bermos/upstreamr/web"
)

// App is a running upstreamr instance.
type App struct {
	Cfg       *config.Config
	Store     store.Store
	DB        *sqlite.DB
	Box       *secrets.Box
	Bus       *bus.Bus
	Creds     *creds.Provider
	Git       *gitcache.Cache
	Tracker   *tracker.Tracker
	Actions   *actions.Service
	Inbox     *inbox.Inbox
	MCP       *mcpserver.Server
	Reconcile *reconcile.Reconciler
	API       *api.Server
	Log       *slog.Logger
	Workspace *domain.Workspace
	workers   []func(context.Context)
}

// New builds an App from config.
func New(ctx context.Context, cfg *config.Config, log *slog.Logger) (*App, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	db, err := sqlite.Open(ctx, cfg.SQLitePath())
	if err != nil {
		return nil, err
	}
	box, created, err := secrets.LoadOrCreate(cfg.SecretKey, cfg.DataDir)
	if err != nil {
		db.Close()
		return nil, err
	}
	if created {
		log.Warn("generated a new secret key in the data dir; set UPSTREAMR_SECRET_KEY in production", "path", filepath.Join(cfg.DataDir, "secret.key"))
	}
	a := &App{Cfg: cfg, Store: db, DB: db, Box: box, Bus: bus.New(), Log: log}
	a.Creds = &creds.Provider{Store: db, Box: box, APIURL: cfg.GitHub.APIURL}
	a.Git = gitcache.New(filepath.Join(cfg.DataDir, "git"), nil)
	a.Tracker = tracker.New(db, cfg, a.Creds, a.Git, a.Bus, log.With("component", "tracker"))
	ws, err := a.seed(ctx)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("seed workspace: %w", err)
	}
	a.Workspace = ws
	a.Git.Ident = func() (string, string) {
		id, err := a.Creds.For(context.Background(), ws.ID)
		if err != nil || id.Login == "" {
			return "", ""
		}
		return id.Login, id.Login + "@users.noreply.github.com"
	}
	a.Git.Token = func() string {
		id, err := a.Creds.For(context.Background(), ws.ID)
		if err != nil {
			return ""
		}
		return id.Token
	}
	a.Actions = actions.New(db, a.Creds, a.Tracker, a.Bus, log.With("component", "actions"))
	a.Inbox = inbox.New(db, a.Bus, box, a.Actions, log.With("component", "inbox"))
	a.Tracker.Signals = a.Inbox
	a.Actions.Notify = a.Inbox.Notify
	a.MCP = mcpserver.New(db, a.Tracker, a.Actions, a.Inbox, log.With("component", "mcp"), cfg.PublicURL, api.Version)
	api.ActionPreview = actions.Preview
	api.SettingsChanged = a.Inbox.ScheduleChanged
	a.API = &api.Server{Store: db, Cfg: cfg, Box: box, Creds: a.Creds, Tracker: a.Tracker, Bus: a.Bus, Log: log.With("component", "api"), Web: web.Dist()}
	a.API.Ext = append(a.API.Ext, &agentapi.Ext{Store: db, Actions: a.Actions, Inbox: a.Inbox, Bus: a.Bus, Box: box, MCP: a.MCP, PublicURL: cfg.PublicURL, Log: log.With("component", "agentapi")})
	a.Reconcile = reconcile.New(db, a.Tracker, a.Actions, a.Creds, a.Bus, a.Inbox, log.With("component", "reconcile"))
	a.API.Ext = append(a.API.Ext, &opsapi.Ext{Store: db, Tracker: a.Tracker, Actions: a.Actions, Reconciler: a.Reconcile, Bus: a.Bus, DeployToken: cfg.DeployToken, Workspace: ws.ID})
	a.workers = append(a.workers, a.Actions.Run, a.Inbox.Run)
	if !cfg.Sync.Disabled {
		a.workers = append(a.workers, a.Reconcile.Run)
	}
	if !cfg.Sync.Disabled {
		a.workers = append(a.workers, a.Tracker.Run)
	}
	return a, nil
}

// AddWorker registers a background worker started by Run.
func (a *App) AddWorker(fn func(context.Context)) { a.workers = append(a.workers, fn) }

// seed creates the configured workspace and applies config defaults.
func (a *App) seed(ctx context.Context) (*domain.Workspace, error) {
	ws, err := a.Store.Workspaces().GetByName(ctx, a.Cfg.Workspace)
	if errors.Is(err, store.ErrNotFound) {
		ws = &domain.Workspace{Name: a.Cfg.Workspace, Settings: domain.WorkspaceSettings{
			Schedule:        domain.DefaultSchedule(),
			Policies:        domain.Policies{AmberAutoApprove: true, RequireForkApproval: true, RequireGreenCI: true, ApprovalTTLHours: 24},
			DebounceSeconds: 600,
		}}
		if err := a.Store.Workspaces().Create(ctx, ws); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	st := ws.Settings
	changed := false
	if a.Cfg.Schedule != nil {
		st.Schedule = a.Cfg.Schedule.Normalize()
		changed = true
	}
	if a.Cfg.Policies != nil {
		st.Policies = *a.Cfg.Policies
		changed = true
	}
	if len(a.Cfg.Categories) > 0 {
		st.Categories = a.Cfg.Categories
		changed = true
	}
	if st.DebounceSeconds == 0 {
		st.DebounceSeconds = 600
		changed = true
	}
	if st.Policies.ApprovalTTLHours == 0 {
		st.Policies.ApprovalTTLHours = 24
		changed = true
	}
	// seed agents by name
	if len(a.Cfg.Agents) > 0 {
		existing, err := a.Store.Agents().List(ctx, ws.ID)
		if err != nil {
			return nil, err
		}
		byName := map[string]domain.Agent{}
		for _, ag := range existing {
			byName[ag.Name] = ag
		}
		for _, ac := range a.Cfg.Agents {
			ag, ok := byName[ac.Name]
			if !ok {
				ag = domain.Agent{WorkspaceID: ws.ID, Name: ac.Name, ClientKind: domain.ClientKind(ac.ClientKind), Delivery: ac.Delivery}
				if ag.ClientKind == "" {
					ag.ClientKind = domain.ClientOther
				}
				if err := a.Store.Agents().Create(ctx, &ag); err != nil {
					return nil, err
				}
			}
			if ac.Default && st.DefaultAgentID != ag.ID {
				st.DefaultAgentID = ag.ID
				changed = true
			}
		}
	}
	if changed {
		if err := a.Store.Workspaces().UpdateSettings(ctx, ws.ID, st); err != nil {
			return nil, err
		}
		ws.Settings = st
	}
	return ws, nil
}

// Handler returns the HTTP handler.
func (a *App) Handler() http.Handler { return a.API.Handler() }

// Run starts workers and the HTTP server until ctx is done.
func (a *App) Run(ctx context.Context) error {
	for _, w := range a.workers {
		go w(ctx)
	}
	srv := &http.Server{Addr: a.Cfg.Listen, Handler: a.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	a.Log.Info("upstreamr listening", "addr", a.Cfg.Listen, "public_url", a.Cfg.PublicURL, "workspace", a.Workspace.Name, "github_oauth", a.Cfg.GitHubConfigured())
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Close releases resources.
func (a *App) Close() error { return a.DB.Close() }
