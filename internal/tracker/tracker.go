// Package tracker is the ledger: it turns forge observations into items,
// landings, revisions and feedback, links them (design section 7), computes
// status conditions and runs the level-triggered sync loop.
package tracker

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/config"
	"github.com/Bermos/upstreamr/internal/creds"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/gitcache"
	"github.com/Bermos/upstreamr/internal/store"
)

// Signaler receives "an agent should look at this item" signals. The inbox
// implements it.
type Signaler interface {
	Signal(ctx context.Context, workspaceID, itemID, reason string, details []string, urgent bool)
}

type nopSignaler struct{}

func (nopSignaler) Signal(context.Context, string, string, string, []string, bool) {}

// Tracker owns sync and the ledger for all workspaces.
type Tracker struct {
	Store   store.Store
	Cfg     *config.Config
	Creds   *creds.Provider
	Git     *gitcache.Cache
	Bus     *bus.Bus
	Signals Signaler
	Log     *slog.Logger

	mu        sync.Mutex
	dirty     map[string]time.Time // repo id -> first marked
	wake      chan struct{}
	lastGit   map[string]time.Time // network -> last full fetch
	notifCond map[string]*notifState
	status    map[string]*SyncStatus
	lastInteg *IntegrationState
}

type notifState struct {
	modified string
	next     time.Time
}

// SyncStatus is shown on the dashboard.
type SyncStatus struct {
	LastRun      time.Time `json:"last_run"`
	LastError    string    `json:"last_error,omitempty"`
	LastDuration string    `json:"last_duration"`
	RateRemain   int       `json:"rate_remaining"`
	RateReset    time.Time `json:"rate_reset"`
	Running      bool      `json:"running"`
}

// New creates a tracker.
func New(s store.Store, cfg *config.Config, cp *creds.Provider, git *gitcache.Cache, b *bus.Bus, log *slog.Logger) *Tracker {
	return &Tracker{
		Store: s, Cfg: cfg, Creds: cp, Git: git, Bus: b, Signals: nopSignaler{}, Log: log,
		dirty: map[string]time.Time{}, wake: make(chan struct{}, 1),
		lastGit: map[string]time.Time{}, notifCond: map[string]*notifState{}, status: map[string]*SyncStatus{},
	}
}

// Status returns the sync status for a workspace.
func (t *Tracker) Status(ws string) SyncStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s, ok := t.status[ws]; ok {
		return *s
	}
	return SyncStatus{}
}

// MarkDirty schedules a sync of one repo soon.
func (t *Tracker) MarkDirty(repoID string) {
	t.mu.Lock()
	if _, ok := t.dirty[repoID]; !ok {
		t.dirty[repoID] = time.Now()
	}
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

// MarkAllDirty schedules a sync of every repo in a workspace.
func (t *Tracker) MarkAllDirty(ctx context.Context, ws string) error {
	repos, err := t.Store.Repos().List(ctx, ws)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.dirty["ensure:"+ws] = time.Now()
	t.mu.Unlock()
	for _, r := range repos {
		t.MarkDirty(r.ID)
	}
	if len(repos) == 0 {
		select {
		case t.wake <- struct{}{}:
		default:
		}
	}
	return nil
}

// Run is the level-triggered loop: dirty repos are synced after a short
// debounce, everything is resynced every RepoInterval, and the notifications
// doorbell is polled at GitHub's requested interval.
func (t *Tracker) Run(ctx context.Context) {
	resync := time.NewTicker(t.Cfg.Sync.RepoInterval)
	defer resync.Stop()
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	t.resyncAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-resync.C:
			t.resyncAll(ctx)
		case <-t.wake:
		case <-tick.C:
		}
		t.pollNotifications(ctx)
		t.processDirty(ctx)
	}
}

func (t *Tracker) resyncAll(ctx context.Context) {
	wss, err := t.Store.Workspaces().List(ctx)
	if err != nil {
		t.Log.Error("list workspaces", "err", err)
		return
	}
	for _, w := range wss {
		if err := t.MarkAllDirty(ctx, w.ID); err != nil {
			t.Log.Error("mark dirty", "err", err)
		}
	}
}

func (t *Tracker) processDirty(ctx context.Context) {
	t.mu.Lock()
	var ready []string
	for id, at := range t.dirty {
		if time.Since(at) >= 2*time.Second {
			ready = append(ready, id)
			delete(t.dirty, id)
		}
	}
	t.mu.Unlock()
	if len(ready) == 0 {
		return
	}
	byWS := map[string][]domain.Repo{}
	ensure := map[string]bool{}
	for _, id := range ready {
		if ws, ok := strings.CutPrefix(id, "ensure:"); ok {
			ensure[ws] = true
			continue
		}
		r, err := t.Store.Repos().Get(ctx, id)
		if err != nil {
			continue
		}
		byWS[r.WorkspaceID] = append(byWS[r.WorkspaceID], *r)
	}
	for ws := range ensure {
		if _, ok := byWS[ws]; !ok {
			byWS[ws] = nil
		}
	}
	for ws, repos := range byWS {
		if err := t.SyncWorkspace(ctx, ws, repos, ensure[ws]); err != nil && !errors.Is(err, context.Canceled) {
			t.Log.Warn("sync failed", "workspace", ws, "err", err)
		}
	}
}

// SyncWorkspace syncs the given repos (all when ensure is set) of a workspace.
func (t *Tracker) SyncWorkspace(ctx context.Context, ws string, repos []domain.Repo, ensure bool) (err error) {
	start := time.Now()
	t.setStatus(ws, func(s *SyncStatus) { s.Running = true })
	defer func() {
		t.setStatus(ws, func(s *SyncStatus) {
			s.Running = false
			s.LastRun = start
			s.LastDuration = time.Since(start).Round(time.Millisecond).String()
			s.LastError = ""
			if err != nil {
				s.LastError = err.Error()
			}
		})
		t.Bus.Publish(bus.Event{Topic: "sync", WorkspaceID: ws})
	}()
	gh, id, err := t.Creds.Client(ctx, ws)
	if err != nil {
		return err
	}
	s := &syncRun{t: t, ws: ws, gh: gh, login: id.Login, touched: map[string]bool{}}
	if ensure {
		if err := s.ensureRepos(ctx); err != nil {
			return err
		}
		repos, err = t.Store.Repos().List(ctx, ws)
		if err != nil {
			return err
		}
	}
	if err := s.loadMembers(ctx); err != nil {
		return err
	}
	var errs []error
	// forks first, so upstream PRs find their fork counterparts
	sort.SliceStable(repos, func(i, j int) bool { return repos[i].Role == domain.RoleFork && repos[j].Role != domain.RoleFork })
	for _, r := range repos {
		if err := s.syncRepo(ctx, r); err != nil {
			errs = append(errs, err)
			t.Log.Warn("repo sync failed", "repo", r.FullName, "err", err)
		}
	}
	if err := s.syncGit(ctx, ensure); err != nil {
		errs = append(errs, err)
		t.Log.Warn("git sync failed", "err", err)
	}
	rem, reset := gh.RateLimit()
	t.setStatus(ws, func(st *SyncStatus) { st.RateRemain, st.RateReset = rem, reset })
	if err := t.RecomputeAll(ctx, ws); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (t *Tracker) setStatus(ws string, fn func(*SyncStatus)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.status[ws]
	if !ok {
		s = &SyncStatus{}
		t.status[ws] = s
	}
	fn(s)
}

// Categorize derives a category from a title using the workspace rules.
func Categorize(rules []domain.Category, title string) string {
	for _, r := range rules {
		re, err := regexp.Compile(r.Match)
		if err != nil {
			continue
		}
		if m := re.FindStringSubmatchIndex(title); m != nil {
			return string(re.ExpandString(nil, r.Category, title, m))
		}
	}
	// default: conventional commit scope or type
	if m := conventional.FindStringSubmatch(title); m != nil {
		if m[2] != "" {
			return m[2]
		}
		return m[1]
	}
	return ""
}

var conventional = regexp.MustCompile(`^(\w+)(?:\(([^)]+)\))?!?:`)
