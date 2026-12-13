// Package opsapi adds the dashboard endpoints for L3 integration builds,
// the desired set, deployments and insights.
package opsapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/actions"
	"github.com/Bermos/upstreamr/internal/api"
	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/reconcile"
	"github.com/Bermos/upstreamr/internal/store"
	"github.com/Bermos/upstreamr/internal/tracker"
)

// Ext is the api.Extension.
type Ext struct {
	Store       store.Store
	Tracker     *tracker.Tracker
	Actions     *actions.Service
	Reconciler  *reconcile.Reconciler
	Bus         *bus.Bus
	DeployToken string
	// Workspace receives deployments posted with the deploy token.
	Workspace string
}

// Routes implements api.Extension.
func (e *Ext) Routes(mux *http.ServeMux, s *api.Server) {
	a := s.Authed
	mux.Handle("GET /api/targets/{id}/builds", a(e.listBuilds))
	mux.Handle("POST /api/targets/{id}/build", a(e.build))
	mux.Handle("PUT /api/targets/{id}/desired", a(e.setDesired))
	mux.Handle("GET /api/builds/{id}/compare", a(e.compare))
	mux.Handle("POST /api/builds/{id}/promote", a(e.promote))
	mux.Handle("GET /api/deployments", a(e.listDeployments))
	mux.HandleFunc("POST /api/deployments", func(w http.ResponseWriter, r *http.Request) {
		// deploy pipelines use the deploy token; the dashboard uses its session
		if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			if e.DeployToken == "" || subtle.ConstantTimeCompare([]byte(tok), []byte(e.DeployToken)) != 1 {
				api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid deploy token"})
				return
			}
			e.recordDeployment(w, r, e.Workspace, "hook")
			return
		}
		a(func(w http.ResponseWriter, r *http.Request) {
			e.recordDeployment(w, r, api.P(r).Workspace.ID, api.By(r))
		}).ServeHTTP(w, r)
	})
	mux.Handle("GET /api/insights", a(e.insights))
}

func (e *Ext) target(r *http.Request) (*domain.IntegrationTarget, error) {
	t, err := e.Store.Targets().Get(r.Context(), r.PathValue("id"))
	if err != nil || t.WorkspaceID != api.P(r).Workspace.ID {
		return nil, store.ErrNotFound
	}
	return t, nil
}

func (e *Ext) listBuilds(w http.ResponseWriter, r *http.Request) {
	t, err := e.target(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	bs, err := e.Store.Builds().ListByTarget(r.Context(), t.ID, api.QInt(r, "limit", 30))
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	if bs == nil {
		bs = []domain.Build{}
	}
	titles := map[string]string{}
	for _, b := range bs {
		for _, x := range append(append([]domain.BuildEntry{}, b.Included...), b.Skipped...) {
			if _, ok := titles[x.ChangeID]; !ok {
				if it, err := e.Store.Items().Get(r.Context(), x.ChangeID); err == nil {
					titles[x.ChangeID] = it.Title
				}
			}
		}
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{"target": t, "builds": bs, "titles": titles})
}

func (e *Ext) build(w http.ResponseWriter, r *http.Request) {
	t, err := e.target(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	b, err := e.Reconciler.Build(r.Context(), t.ID, true)
	if err != nil {
		if errors.Is(err, reconcile.ErrNotL3) {
			err = &actions.UserError{Msg: err.Error()}
		}
		api.WriteErr(w, err)
		return
	}
	api.WriteJSON(w, http.StatusOK, b)
}

// setDesired replaces the desired set. The developer editing it in the
// dashboard is the amber approval.
func (e *Ext) setDesired(w http.ResponseWriter, r *http.Request) {
	t, err := e.target(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	var in struct {
		Set     []string `json:"set"`
		Version int      `json:"version"`
	}
	if err := api.ReadJSON(r, &in); err != nil {
		api.WriteErr(w, err)
		return
	}
	seen := map[string]bool{}
	var set []string
	for _, id := range in.Set {
		if seen[id] {
			continue
		}
		it, err := e.Store.Items().Get(r.Context(), id)
		if err != nil || it.WorkspaceID != t.WorkspaceID || it.Kind != domain.KindChange {
			api.WriteErr(w, &actions.UserError{Msg: "not a change in this workspace: " + id})
			return
		}
		seen[id] = true
		set = append(set, id)
	}
	if err := e.Store.Targets().SetDesired(r.Context(), t.ID, set, in.Version); err != nil {
		api.WriteErr(w, err)
		return
	}
	b, _ := json.Marshal(map[string]any{"target": t.ID, "set": set, "by": api.By(r)})
	_, _ = e.Store.Events().Append(r.Context(), &domain.Event{WorkspaceID: t.WorkspaceID, Source: "dashboard", Type: "integration.desired_changed", Payload: b})
	e.Reconciler.Kick()
	e.Bus.Publish(bus.Event{Topic: "settings", WorkspaceID: t.WorkspaceID})
	t, _ = e.Store.Targets().Get(r.Context(), t.ID)
	api.WriteJSON(w, http.StatusOK, t)
}

func (e *Ext) buildFor(r *http.Request) (*domain.Build, *domain.IntegrationTarget, error) {
	b, err := e.Store.Builds().Get(r.Context(), r.PathValue("id"))
	if err != nil || b.WorkspaceID != api.P(r).Workspace.ID {
		return nil, nil, store.ErrNotFound
	}
	t, err := e.Store.Targets().Get(r.Context(), b.TargetID)
	if err != nil {
		return nil, nil, err
	}
	return b, t, nil
}

// compare shows how a build differs from the branch as it is now (the L3
// migration check: the first build is compared tree for tree).
func (e *Ext) compare(w http.ResponseWriter, r *http.Request) {
	b, t, err := e.buildFor(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	g, _, tipRef, _, err := e.Tracker.TargetGit(r.Context(), t)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	tip := g.RevParse(r.Context(), tipRef)
	if tip == "" || b.ResultSHA == "" {
		api.WriteJSON(w, http.StatusOK, map[string]any{"identical": false, "diff": "", "note": "branch or build result missing"})
		return
	}
	same := g.TreeOf(r.Context(), tip) == g.TreeOf(r.Context(), b.ResultSHA)
	diff := ""
	if !same {
		diff, err = g.Diff(r.Context(), tip, b.ResultSHA, 512<<10)
		if err != nil {
			api.WriteErr(w, err)
			return
		}
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{"identical": same, "branch_sha": tip, "build_sha": b.ResultSHA, "diff": diff})
}

// promote moves the branch to a build (or back to an older one). Clicking
// it is the developer's approval.
func (e *Ext) promote(w http.ResponseWriter, r *http.Request) {
	b, t, err := e.buildFor(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	if b.ResultSHA == "" {
		api.WriteErr(w, &actions.UserError{Msg: "this build has no result"})
		return
	}
	p := api.P(r)
	a, err := e.Actions.Request(r.Context(), p.Workspace.ID, "", actions.KindPromote, actions.Payload{TargetID: t.ID, BuildID: b.ID, SHA: b.ResultSHA}, api.By(r))
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	if a.Status == domain.ActionPending {
		if _, err := e.Actions.Decide(r.Context(), p.Workspace.ID, p.User.ID, p.Device, []string{a.ID}, "approve", ""); err != nil {
			api.WriteErr(w, err)
			return
		}
	}
	if err := e.Actions.Execute(r.Context(), a.ID); err != nil {
		api.WriteErr(w, &actions.UserError{Msg: "promote failed: " + err.Error()})
		return
	}
	a, _ = e.Store.Actions().Get(r.Context(), a.ID)
	api.WriteJSON(w, http.StatusOK, a)
}

func (e *Ext) listDeployments(w http.ResponseWriter, r *http.Request) {
	ds, err := e.Store.Deployments().List(r.Context(), api.P(r).Workspace.ID, api.QInt(r, "limit", 50))
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	if ds == nil {
		ds = []domain.Deployment{}
	}
	api.WriteJSON(w, http.StatusOK, ds)
}

func (e *Ext) recordDeployment(w http.ResponseWriter, r *http.Request, ws, source string) {
	ctx := r.Context()
	var in struct {
		Environment string `json:"environment"`
		SHA         string `json:"sha"`
		TargetID    string `json:"target_id"`
		Source      string `json:"source"`
	}
	if err := api.ReadJSON(r, &in); err != nil {
		api.WriteErr(w, err)
		return
	}
	in.SHA = strings.TrimSpace(strings.ToLower(in.SHA))
	if in.Environment == "" || len(in.SHA) < 7 || strings.Trim(in.SHA, "0123456789abcdef") != "" {
		api.WriteErr(w, &actions.UserError{Msg: "environment and a hex sha are required"})
		return
	}
	if in.Source != "" {
		source += ":" + in.Source
	}
	d := &domain.Deployment{WorkspaceID: ws, TargetID: in.TargetID, Environment: in.Environment, SHA: in.SHA, Source: source, ObservedAt: time.Now().UTC()}
	// resolve short SHAs and the target through the integration build
	out := map[string]any{}
	if b, err := e.Store.Builds().FindBySHA(ctx, ws, in.SHA); err == nil {
		d.SHA, out["build"] = b.ResultSHA, b
		if d.TargetID == "" {
			d.TargetID = b.TargetID
		}
	}
	if err := e.Store.Deployments().Create(ctx, d); err != nil {
		api.WriteErr(w, err)
		return
	}
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		_ = e.Tracker.MarkAllDirty(bg, ws)
	}()
	out["deployment"] = d
	api.WriteJSON(w, http.StatusCreated, out)
}

// ---- insights ----

type stageStat struct {
	Stage    string  `json:"stage"`
	Count    int     `json:"count"`
	MedianH  float64 `json:"median_hours"`
	P90H     float64 `json:"p90_hours"`
	Examples int     `json:"-"`
}

type repoLatency struct {
	Repo    string  `json:"repo"`
	PRs     int     `json:"prs"`
	MedianH float64 `json:"median_first_response_hours"`
	Waiting int     `json:"waiting_for_first_response"`
}

type week struct {
	Week       string `json:"week"`
	Integrated int    `json:"integrated"`
	Deployed   int    `json:"deployed"`
	Upstreamed int    `json:"upstreamed"`
	Dropped    int    `json:"dropped"`
}

func (e *Ext) insights(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws := api.P(r).Workspace.ID
	items, err := e.Store.Items().List(ctx, store.ItemFilter{WorkspaceID: ws, Kind: domain.KindChange, Limit: 5000})
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	durs := map[string][]float64{}
	carry := 0
	byCat := map[string]int{}
	weeks := map[string]*week{}
	wk := func(t time.Time) *week {
		y, n := t.ISOWeek()
		k := fmt.Sprintf("%d-W%02d", y, n)
		if weeks[k] == nil {
			weeks[k] = &week{Week: k}
		}
		return weeks[k]
	}
	cutoff := time.Now().AddDate(0, 0, -7*12)
	for _, it := range items {
		start := it.CreatedAt
		ls, _ := e.Store.Landings().ListByItem(ctx, it.ID)
		for _, l := range ls {
			if l.Side == domain.SideFork && !l.ForgeCreated.IsZero() && l.ForgeCreated.Before(start) {
				start = l.ForgeCreated
			}
		}
		c := it.Conditions
		stage := func(name, cond string) {
			if c.True(cond) && !c[cond].Since.IsZero() && c[cond].Since.After(start) {
				durs[name] = append(durs[name], c[cond].Since.Sub(start).Hours())
			}
		}
		stage("fork → integrated", domain.CondIntegrated)
		stage("fork → deployed", domain.CondDeployed)
		stage("fork → upstream merged", domain.CondUpstreamMerged)
		if c.True(domain.CondIntegrated) && !c.True(domain.CondUpstreamMerged) && !it.Archived {
			carry++
			cat := it.Category
			if cat == "" {
				cat = "uncategorized"
			}
			byCat[cat]++
		}
		for cond, f := range map[string]func(*week){
			domain.CondIntegrated:     func(x *week) { x.Integrated++ },
			domain.CondDeployed:       func(x *week) { x.Deployed++ },
			domain.CondUpstreamMerged: func(x *week) { x.Upstreamed++ },
			domain.CondDropped:        func(x *week) { x.Dropped++ },
		} {
			if c.True(cond) && c[cond].Since.After(cutoff) {
				f(wk(c[cond].Since))
			}
		}
	}
	stages := []stageStat{}
	for _, name := range []string{"fork → integrated", "fork → deployed", "fork → upstream merged"} {
		d := durs[name]
		stages = append(stages, stageStat{Stage: name, Count: len(d), MedianH: quantile(d, 0.5), P90H: quantile(d, 0.9)})
	}
	weekList := []week{}
	for _, x := range weeks {
		weekList = append(weekList, *x)
	}
	sort.Slice(weekList, func(i, j int) bool { return weekList[i].Week < weekList[j].Week })

	// upstream first-response latency per repo
	repos, _ := e.Store.Repos().List(ctx, ws)
	lat := []repoLatency{}
	for _, rp := range repos {
		if rp.Role != domain.RoleUpstream {
			continue
		}
		ls, _ := e.Store.Landings().ListByRepo(ctx, rp.ID, false)
		rl := repoLatency{Repo: rp.FullName}
		var d []float64
		for _, l := range ls {
			if l.Kind != domain.LandingPR || l.ItemID == "" || l.ForgeCreated.IsZero() {
				continue
			}
			rl.PRs++
			fbs, _ := e.Store.Feedback().ListByItem(ctx, l.ItemID, false)
			first := time.Time{}
			for _, f := range fbs {
				if f.LandingID != l.ID || f.SourceKind == "check" || f.SourceKind == "rejection" {
					continue
				}
				if first.IsZero() || f.CreatedAt.Before(first) {
					first = f.CreatedAt
				}
			}
			if first.IsZero() {
				if l.State.IsOpen() {
					rl.Waiting++
				}
				continue
			}
			d = append(d, first.Sub(l.ForgeCreated).Hours())
		}
		rl.MedianH = quantile(d, 0.5)
		if rl.PRs > 0 {
			lat = append(lat, rl)
		}
	}

	// carry stack over time from integration builds
	type point struct {
		At    time.Time `json:"at"`
		Count int       `json:"count"`
		Seq   int       `json:"seq"`
	}
	carryHist := []point{}
	ts, _ := e.Store.Targets().List(ctx, ws)
	for _, t := range ts {
		bs, _ := e.Store.Builds().ListByTarget(ctx, t.ID, 200)
		for i := len(bs) - 1; i >= 0; i-- {
			if bs[i].Status != reconcile.StatusFailed {
				carryHist = append(carryHist, point{At: bs[i].CreatedAt, Count: len(bs[i].Included), Seq: bs[i].Seq})
			}
		}
	}

	// actions by outcome
	acts, _ := e.Store.Actions().List(ctx, store.ActionFilter{WorkspaceID: ws, Limit: 5000})
	outcomes := map[string]map[string]int{}
	for _, a := range acts {
		if outcomes[a.Kind] == nil {
			outcomes[a.Kind] = map[string]int{}
		}
		outcomes[a.Kind][string(a.Status)]++
	}
	cats := []map[string]any{}
	keys := make([]string, 0, len(byCat))
	for k := range byCat {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b string) int { return byCat[b] - byCat[a] })
	for _, k := range keys {
		cats = append(cats, map[string]any{"category": k, "count": byCat[k]})
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{
		"stages":          stages,
		"carry_stack":     carry,
		"carry_by_cat":    cats,
		"carry_history":   carryHist,
		"weeks":           weekList,
		"review_latency":  lat,
		"action_outcomes": outcomes,
	})
}

func quantile(xs []float64, q float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	i := int(q * float64(len(s)-1))
	return float64(int(s[i]*10+0.5)) / 10
}
