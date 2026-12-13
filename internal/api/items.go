package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
	"github.com/Bermos/upstreamr/internal/tracker"
)

func by(r *http.Request) string { return "user:" + P(r).User.Login }

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	p := P(r)
	tok, err := s.Store.Users().GetToken(r.Context(), p.User.ID, "github")
	connected := err == nil
	scopes := ""
	if connected {
		scopes = tok.Scopes
	}
	repos, _ := s.Store.Repos().List(r.Context(), p.Workspace.ID)
	writeJSON(w, map[string]any{
		"user":              p.User,
		"role":              p.Role,
		"workspace":         map[string]any{"id": p.Workspace.ID, "name": p.Workspace.Name},
		"github_connected":  connected,
		"github_scopes":     scopes,
		"github_configured": s.Cfg.GitHubConfigured(),
		"webhooks":          s.Cfg.GitHub.WebhookSecret != "",
		"public_url":        s.Cfg.PublicURL,
		"repo_count":        len(repos),
		"sync":              s.Tracker.Status(p.Workspace.ID),
		"version":           Version,
	})
}

// Version is set by main.
var Version = "dev"

// Overview is the home screen payload.
type Overview struct {
	Actions       []ActionView              `json:"actions"`
	HumanFeedback []FeedbackView            `json:"human_feedback"`
	Problems      []domain.Item             `json:"problems"`
	Counts        map[string]map[string]int `json:"counts"`
	Recent        []domain.Event            `json:"recent"`
	Pause         *domain.Pause             `json:"pause,omitempty"`
}

// ActionView is an action with its item title.
type ActionView struct {
	domain.Action
	ItemTitle string `json:"item_title"`
	Preview   any    `json:"preview"`
}

// FeedbackView is feedback with its item title.
type FeedbackView struct {
	domain.Feedback
	ItemTitle string `json:"item_title"`
}

// ActionPreview is set by the actions package to render a payload.
var ActionPreview = func(a domain.Action) any { return nil }

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws := P(r).Workspace.ID
	ov := Overview{Counts: map[string]map[string]int{"change": {}, "issue": {}}}
	acts, err := s.Store.Actions().List(ctx, store.ActionFilter{WorkspaceID: ws, Status: []domain.ActionStatus{domain.ActionPending}, Limit: 500})
	if err != nil {
		WriteErr(w, err)
		return
	}
	titles := map[string]string{}
	title := func(id string) string {
		if t, ok := titles[id]; ok {
			return t
		}
		if it, err := s.Store.Items().Get(ctx, id); err == nil {
			titles[id] = it.Title
		}
		return titles[id]
	}
	for _, a := range acts {
		if a.Tier == domain.TierGreen {
			continue
		}
		ov.Actions = append(ov.Actions, ActionView{Action: a, ItemTitle: title(a.ItemID), Preview: ActionPreview(a)})
	}
	fbs, err := s.Store.Feedback().ListOpen(ctx, ws)
	if err != nil {
		WriteErr(w, err)
		return
	}
	for _, f := range fbs {
		if f.State == domain.FeedbackHuman {
			ov.HumanFeedback = append(ov.HumanFeedback, FeedbackView{Feedback: f, ItemTitle: title(f.ItemID)})
		}
	}
	archived := false
	items, err := s.Store.Items().List(ctx, store.ItemFilter{WorkspaceID: ws, Archived: &archived})
	if err != nil {
		WriteErr(w, err)
		return
	}
	for _, it := range items {
		ov.Counts[string(it.Kind)][string(it.Stage)]++
		c := it.Conditions
		if c.True(domain.CondDrifted) || c.True(domain.CondConflicted) || c.True(domain.CondCIFailing) || c.True("LinkSuggested") || (it.Kind == domain.KindIssue && c.True(domain.CondNeedsYou)) {
			if !c.True(domain.CondDropped) {
				ov.Problems = append(ov.Problems, it)
			}
		}
	}
	ov.Recent, _ = s.Store.Events().List(ctx, store.EventFilter{WorkspaceID: ws, Limit: 30})
	if p, err := s.Store.Pauses().Active(ctx, ws, time.Now()); err == nil {
		ov.Pause = p
	}
	if ov.Actions == nil {
		ov.Actions = []ActionView{}
	}
	if ov.HumanFeedback == nil {
		ov.HumanFeedback = []FeedbackView{}
	}
	if ov.Problems == nil {
		ov.Problems = []domain.Item{}
	}
	writeJSON(w, ov)
}

// ItemCard is an item with what a board card needs.
type ItemCard struct {
	domain.Item
	Repos    []string `json:"repos"`
	Landings []struct {
		Repo   string              `json:"repo"`
		Number int                 `json:"number"`
		Side   domain.Side         `json:"side"`
		Kind   domain.LandingKind  `json:"kind"`
		State  domain.LandingState `json:"state"`
		URL    string              `json:"url"`
	} `json:"landings"`
	OpenFeedback   int `json:"open_feedback"`
	PendingActions int `json:"pending_actions"`
}

func (s *Server) handleListItems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws := P(r).Workspace.ID
	q := r.URL.Query()
	f := store.ItemFilter{WorkspaceID: ws, Kind: domain.ItemKind(q.Get("kind")), Stage: domain.Stage(q.Get("stage")), Condition: q.Get("condition"), Category: q.Get("category"), Query: q.Get("q"), OwnerAgent: q.Get("agent"), Limit: qint(r, "limit", 1000)}
	if q.Get("repo") != "" {
		if rp, err := s.Store.Repos().GetByName(ctx, ws, q.Get("repo")); err == nil {
			f.RepoID = rp.ID
		}
	}
	if q.Get("archived") != "all" {
		b := q.Get("archived") == "true"
		f.Archived = &b
	}
	if d := q.Get("since_days"); d != "" {
		f.UpdatedSince = time.Now().AddDate(0, 0, -qint(r, "since_days", 7))
	}
	items, err := s.Store.Items().List(ctx, f)
	if err != nil {
		WriteErr(w, err)
		return
	}
	cards, err := s.cards(ctx, ws, items)
	if err != nil {
		WriteErr(w, err)
		return
	}
	writeJSON(w, cards)
}

func (s *Server) cards(ctx context.Context, ws string, items []domain.Item) ([]ItemCard, error) {
	repos, err := s.Store.Repos().List(ctx, ws)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, rp := range repos {
		names[rp.ID] = rp.FullName
	}
	all, err := s.Store.Landings().ListWorkspace(ctx, ws)
	if err != nil {
		return nil, err
	}
	byItem := map[string][]domain.Landing{}
	for _, l := range all {
		byItem[l.ItemID] = append(byItem[l.ItemID], l)
	}
	fbs, _ := s.Store.Feedback().ListOpen(ctx, ws)
	openFB := map[string]int{}
	for _, f := range fbs {
		openFB[f.ItemID]++
	}
	acts, _ := s.Store.Actions().List(ctx, store.ActionFilter{WorkspaceID: ws, Status: []domain.ActionStatus{domain.ActionPending}, Limit: 1000})
	pend := map[string]int{}
	for _, a := range acts {
		pend[a.ItemID]++
	}
	out := make([]ItemCard, 0, len(items))
	for _, it := range items {
		c := ItemCard{Item: it, Repos: []string{}, OpenFeedback: openFB[it.ID], PendingActions: pend[it.ID]}
		seen := map[string]bool{}
		for _, l := range byItem[it.ID] {
			n := names[l.RepoID]
			if !seen[n] {
				seen[n] = true
				c.Repos = append(c.Repos, n)
			}
			c.Landings = append(c.Landings, struct {
				Repo   string              `json:"repo"`
				Number int                 `json:"number"`
				Side   domain.Side         `json:"side"`
				Kind   domain.LandingKind  `json:"kind"`
				State  domain.LandingState `json:"state"`
				URL    string              `json:"url"`
			}{n, l.Number, l.Side, l.Kind, l.State, l.URL})
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *Server) handleGetItem(w http.ResponseWriter, r *http.Request) {
	d, err := s.Tracker.Dossier(r.Context(), P(r).Workspace.ID, r.PathValue("id"))
	if err != nil {
		WriteErr(w, err)
		return
	}
	writeJSON(w, d)
}

func (s *Server) handlePatchItem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Title        *string `json:"title"`
		Intent       *string `json:"intent"`
		Category     *string `json:"category"`
		Archived     *bool   `json:"archived"`
		OwnerAgentID *string `json:"owner_agent_id"`
	}
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	it, err := s.Tracker.UpdateItem(r.Context(), P(r).Workspace.ID, r.PathValue("id"), func(it *domain.Item) error {
		if in.Title != nil && strings.TrimSpace(*in.Title) != "" {
			it.Title = *in.Title
		}
		if in.Intent != nil {
			it.Intent = *in.Intent
		}
		if in.Category != nil {
			it.Category = *in.Category
		}
		if in.Archived != nil {
			it.Archived = *in.Archived
		}
		if in.OwnerAgentID != nil {
			it.OwnerAgentID = *in.OwnerAgentID
		}
		return nil
	})
	if err != nil {
		WriteErr(w, err)
		return
	}
	writeJSON(w, it)
}

func (s *Server) handleCreateItem(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Existing string          `json:"existing"`
		Kind     domain.ItemKind `json:"kind"`
		Title    string          `json:"title"`
		Intent   string          `json:"intent"`
		Landings []string        `json:"landings"`
	}
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	it, warnings, err := s.Tracker.RegisterItem(r.Context(), P(r).Workspace.ID, in.Existing, in.Kind, in.Title, in.Intent, in.Landings, by(r))
	if err != nil {
		WriteErr(w, err)
		return
	}
	writeJSON(w, map[string]any{"item": it, "warnings": warnings})
}

func (s *Server) handleAddNote(w http.ResponseWriter, r *http.Request) {
	var in struct{ Kind, Body string }
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	n, err := s.Tracker.AddNote(r.Context(), P(r).Workspace.ID, r.PathValue("id"), in.Kind, in.Body, by(r))
	if err != nil {
		WriteErr(w, err)
		return
	}
	writeJSON(w, n)
}

func (s *Server) handleLinkItems(w http.ResponseWriter, r *http.Request) {
	var in struct {
		To   string              `json:"to"`
		Kind domain.ItemLinkKind `json:"kind"`
	}
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	if err := s.Tracker.LinkItems(r.Context(), P(r).Workspace.ID, r.PathValue("id"), in.To, in.Kind, by(r)); err != nil {
		WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleUnlinkItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if err := s.Tracker.UnlinkItems(r.Context(), P(r).Workspace.ID, r.PathValue("id"), q.Get("to"), domain.ItemLinkKind(q.Get("kind"))); err != nil {
		WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSuggestion(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Accept bool `json:"accept"`
	}
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	ws, id := P(r).Workspace.ID, r.PathValue("id")
	if in.Accept {
		target, err := s.Tracker.AcceptSuggestion(r.Context(), ws, id, by(r))
		if err != nil {
			WriteErr(w, err)
			return
		}
		writeJSON(w, map[string]string{"item_id": target})
		return
	}
	if err := s.Tracker.DismissSuggestion(r.Context(), ws, id); err != nil {
		WriteErr(w, err)
		return
	}
	writeJSON(w, map[string]string{"item_id": id})
}

func (s *Server) handleDiff(w http.ResponseWriter, r *http.Request) {
	d, err := s.Tracker.ItemDiff(r.Context(), P(r).Workspace.ID, r.PathValue("id"), 2<<20)
	if err != nil {
		WriteErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(d))
}

func (s *Server) handleRangeDiff(w http.ResponseWriter, r *http.Request) {
	d, err := s.Tracker.RangeDiff(r.Context(), P(r).Workspace.ID, r.PathValue("id"), qint(r, "from", 0), qint(r, "to", 0))
	if err != nil {
		WriteErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(d))
}

func (s *Server) handleMoveLanding(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ItemID string `json:"item_id"`
	}
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	if err := s.Tracker.LinkLanding(r.Context(), P(r).Workspace.ID, r.PathValue("id"), in.ItemID, by(r)); err != nil {
		WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleSplitLanding(w http.ResponseWriter, r *http.Request) {
	it, err := s.Tracker.UnlinkLanding(r.Context(), P(r).Workspace.ID, r.PathValue("id"), by(r))
	if err != nil {
		WriteErr(w, err)
		return
	}
	writeJSON(w, it)
}

func (s *Server) handleFeedbackState(w http.ResponseWriter, r *http.Request) {
	var in struct {
		State    domain.FeedbackState `json:"state"`
		Revision string               `json:"revision"`
	}
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	f, err := s.Tracker.SetFeedbackState(r.Context(), P(r).Workspace.ID, r.PathValue("id"), in.State, in.Revision, by(r))
	if err != nil {
		WriteErr(w, err)
		return
	}
	writeJSON(w, f)
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	evs, err := s.Store.Events().List(r.Context(), store.EventFilter{WorkspaceID: P(r).Workspace.ID, ItemID: r.URL.Query().Get("item"), Limit: qint(r, "limit", 100)})
	if err != nil {
		WriteErr(w, err)
		return
	}
	if evs == nil {
		evs = []domain.Event{}
	}
	writeJSON(w, evs)
}

// handleStream is the dashboard's live update stream (SSE).
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	ws := P(r).Workspace.ID
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, cancel := s.Bus.Subscribe()
	defer cancel()
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case e, ok := <-ch:
			if !ok {
				return
			}
			if e.WorkspaceID != ws && e.WorkspaceID != "" {
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: {\"id\":%q,\"agent_id\":%q}\n\n", e.Topic, e.ID, e.AgentID)
			fl.Flush()
		}
	}
}

// ---- repos, targets, settings ----

func (s *Server) handleListRepos(w http.ResponseWriter, r *http.Request) {
	repos, err := s.Store.Repos().List(r.Context(), P(r).Workspace.ID)
	if err != nil {
		WriteErr(w, err)
		return
	}
	if repos == nil {
		repos = []domain.Repo{}
	}
	writeJSON(w, repos)
}

func (s *Server) handleAddRepo(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string          `json:"name"`
		Role     domain.RepoRole `json:"role"`
		Upstream string          `json:"upstream"`
	}
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	in.Name = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(in.Name, "https://github.com/"), "gh:"))
	if strings.Count(in.Name, "/") != 1 || (in.Role != domain.RoleFork && in.Role != domain.RoleUpstream) {
		writeErr(w, http.StatusBadRequest, "want name owner/repo and role fork or upstream")
		return
	}
	ws := P(r).Workspace.ID
	gh, _, err := s.Creds.Client(r.Context(), ws)
	if err != nil {
		WriteErr(w, err)
		return
	}
	rp, err := tracker.ResolveRepo(r.Context(), s.Store, gh, ws, in.Name, in.Role, in.Upstream)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_ = s.Tracker.MarkAllDirty(r.Context(), ws)
	s.Bus.Publish(bus.Event{Topic: "settings", WorkspaceID: ws})
	writeJSON(w, rp)
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	rp, err := s.Store.Repos().Get(r.Context(), r.PathValue("id"))
	if err != nil || rp.WorkspaceID != P(r).Workspace.ID {
		WriteErr(w, store.ErrNotFound)
		return
	}
	if err := s.Store.Repos().Delete(r.Context(), rp.ID); err != nil {
		WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListTargets(w http.ResponseWriter, r *http.Request) {
	ts, err := s.Store.Targets().List(r.Context(), P(r).Workspace.ID)
	if err != nil {
		WriteErr(w, err)
		return
	}
	if ts == nil {
		ts = []domain.IntegrationTarget{}
	}
	writeJSON(w, ts)
}

func (s *Server) handleSaveTarget(w http.ResponseWriter, r *http.Request) {
	var in domain.IntegrationTarget
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	ws := P(r).Workspace.ID
	rp, err := s.Store.Repos().Get(r.Context(), in.RepoID)
	if err != nil || rp.WorkspaceID != ws || rp.Role != domain.RoleFork {
		writeErr(w, http.StatusBadRequest, "repo_id must be a fork in this workspace")
		return
	}
	if in.Branch == "" || in.BaseRef == "" {
		writeErr(w, http.StatusBadRequest, "branch and base_ref are required")
		return
	}
	if in.BuildMode != "" && in.BuildMode != domain.BuildMerge && in.BuildMode != domain.BuildReplay {
		writeErr(w, http.StatusBadRequest, "build_mode must be merge or replay")
		return
	}
	in.WorkspaceID = ws
	if err := s.Store.Targets().Upsert(r.Context(), &in); err != nil {
		WriteErr(w, err)
		return
	}
	_ = s.Tracker.MarkAllDirty(r.Context(), ws)
	writeJSON(w, in)
}

func (s *Server) handleDeleteTarget(w http.ResponseWriter, r *http.Request) {
	t, err := s.Store.Targets().Get(r.Context(), r.PathValue("id"))
	if err != nil || t.WorkspaceID != P(r).Workspace.ID {
		WriteErr(w, store.ErrNotFound)
		return
	}
	if err := s.Store.Targets().Delete(r.Context(), t.ID); err != nil {
		WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	ws, err := s.Store.Workspaces().Get(r.Context(), P(r).Workspace.ID)
	if err != nil {
		WriteErr(w, err)
		return
	}
	st := ws.Settings
	st.Schedule = st.Schedule.Normalize()
	writeJSON(w, map[string]any{"settings": st, "crons": st.Schedule.Crons()})
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var in domain.WorkspaceSettings
	if err := ReadJSON(r, &in); err != nil {
		WriteErr(w, err)
		return
	}
	if P(r).Role != "owner" {
		writeErr(w, http.StatusForbidden, "only owners can change settings")
		return
	}
	for _, c := range in.Categories {
		if _, err := compileRe(c.Match); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("category %q: %v", c.Match, err))
			return
		}
	}
	in.Schedule = in.Schedule.Normalize()
	ws := P(r).Workspace.ID
	if err := s.Store.Workspaces().UpdateSettings(r.Context(), ws, in); err != nil {
		WriteErr(w, err)
		return
	}
	SettingsChanged(r.Context(), ws)
	s.Bus.Publish(bus.Event{Topic: "settings", WorkspaceID: ws})
	writeJSON(w, map[string]any{"settings": in, "crons": in.Schedule.Crons()})
}

// SettingsChanged is a hook for the inbox (schedule_changed work items).
var SettingsChanged = func(ctx context.Context, ws string) {}

func (s *Server) handleExportSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws := P(r).Workspace
	repos, _ := s.Store.Repos().List(ctx, ws.ID)
	targets, _ := s.Store.Targets().List(ctx, ws.ID)
	names := map[string]string{}
	for _, rp := range repos {
		names[rp.ID] = rp.FullName
	}
	type repoOut struct {
		Name     string `yaml:"name"`
		Role     string `yaml:"role"`
		Upstream string `yaml:"upstream,omitempty"`
	}
	type targetOut struct {
		Repo        string `yaml:"repo"`
		Branch      string `yaml:"branch"`
		Base        string `yaml:"base"`
		Environment string `yaml:"environment,omitempty"`
		Build       string `yaml:"build"`
		Reconcile   bool   `yaml:"reconcile,omitempty"`
	}
	out := struct {
		Workspace   string            `yaml:"workspace"`
		Repos       []repoOut         `yaml:"repos"`
		Integration []targetOut       `yaml:"integration,omitempty"`
		Categories  []domain.Category `yaml:"categories,omitempty"`
		Schedule    domain.Schedule   `yaml:"schedule"`
		Policies    domain.Policies   `yaml:"policies"`
	}{Workspace: ws.Name, Categories: ws.Settings.Categories, Schedule: ws.Settings.Schedule.Normalize(), Policies: ws.Settings.Policies}
	for _, rp := range repos {
		out.Repos = append(out.Repos, repoOut{Name: rp.FullName, Role: string(rp.Role), Upstream: names[rp.UpstreamRepoID]})
	}
	sort.Slice(out.Repos, func(i, j int) bool { return out.Repos[i].Role > out.Repos[j].Role })
	for _, t := range targets {
		out.Integration = append(out.Integration, targetOut{Repo: names[t.RepoID], Branch: t.Branch, Base: t.BaseRef, Environment: t.Environment, Build: string(t.BuildMode), Reconcile: t.Reconcile})
	}
	b, err := yaml.Marshal(out)
	if err != nil {
		WriteErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.Header().Set("Content-Disposition", `attachment; filename="upstreamr.yaml"`)
	_, _ = w.Write(b)
}

func (s *Server) handleSync(w http.ResponseWriter, r *http.Request) {
	ws := P(r).Workspace.ID
	if _, err := s.Creds.For(r.Context(), ws); err != nil {
		WriteErr(w, err)
		return
	}
	if err := s.Tracker.MarkAllDirty(r.Context(), ws); err != nil {
		WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func compileRe(s string) (*regexp.Regexp, error) { return regexp.Compile(s) }
