// Package agentapi adds the dashboard endpoints for actions, approvals,
// agents, tokens, the work inbox and pauses, the bearer-token endpoints the
// channel shim uses, and the MCP OAuth authorization server.
package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/actions"
	"github.com/Bermos/upstreamr/internal/api"
	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/inbox"
	"github.com/Bermos/upstreamr/internal/mcpserver"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store"
)

// Ext is the api.Extension.
type Ext struct {
	Store     store.Store
	Actions   *actions.Service
	Inbox     *inbox.Inbox
	Bus       *bus.Bus
	Box       *secrets.Box
	MCP       *mcpserver.Server
	PublicURL string
	Log       *slog.Logger
}

// Routes implements api.Extension.
func (e *Ext) Routes(mux *http.ServeMux, s *api.Server) {
	a := s.Authed
	// actions and approvals
	mux.Handle("GET /api/actions", a(e.listActions))
	mux.Handle("POST /api/actions", a(e.requestAction))
	mux.Handle("POST /api/actions/{id}/cancel", a(e.cancelAction))
	mux.Handle("POST /api/approvals", a(e.decide))
	// agents and tokens
	mux.Handle("GET /api/agents", a(e.listAgents))
	mux.Handle("POST /api/agents", a(e.saveAgent))
	mux.Handle("PUT /api/agents/{id}", a(e.saveAgent))
	mux.Handle("DELETE /api/agents/{id}", a(e.deleteAgent))
	mux.Handle("GET /api/agents/{id}/tokens", a(e.listTokens))
	mux.Handle("POST /api/agents/{id}/tokens", a(e.createToken))
	mux.Handle("DELETE /api/tokens/{id}", a(e.revokeToken))
	mux.Handle("GET /api/agents/{id}/schedule", a(e.agentSchedule))
	// inbox
	mux.Handle("GET /api/work", a(e.listWork))
	mux.Handle("POST /api/work/{id}/dispatch", a(e.dispatch))
	mux.Handle("POST /api/work/{id}/done", a(e.workDone))
	// pauses
	mux.Handle("GET /api/pauses", a(e.listPauses))
	mux.Handle("POST /api/pauses", a(e.savePause))
	mux.Handle("PUT /api/pauses/{id}", a(e.savePause))
	mux.Handle("DELETE /api/pauses/{id}", a(e.deletePause))
	// bearer-token endpoints for agents without MCP (the channel shim)
	mux.HandleFunc("GET /api/agent/stream", e.agentStream)
	mux.HandleFunc("GET /api/agent/work", e.agentWork)
	mux.HandleFunc("POST /api/agent/work/{id}/done", e.agentWorkDone)
	// MCP and OAuth
	if e.MCP != nil {
		e.MCP.Routes(mux)
	}
	e.oauthRoutes(mux, s)
}

// ---- actions ----

func (e *Ext) listActions(w http.ResponseWriter, r *http.Request) {
	f := store.ActionFilter{WorkspaceID: api.P(r).Workspace.ID, ItemID: r.URL.Query().Get("item"), Limit: api.QInt(r, "limit", 100)}
	if st := r.URL.Query().Get("status"); st != "" {
		for _, x := range strings.Split(st, ",") {
			f.Status = append(f.Status, domain.ActionStatus(x))
		}
	}
	as, err := e.Store.Actions().List(r.Context(), f)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	type view struct {
		domain.Action
		Preview any `json:"preview"`
	}
	out := make([]view, 0, len(as))
	for _, x := range as {
		out = append(out, view{Action: x, Preview: actions.Preview(x)})
	}
	api.WriteJSON(w, http.StatusOK, out)
}

func (e *Ext) requestAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ItemID  string          `json:"item_id"`
		Kind    string          `json:"kind"`
		Payload actions.Payload `json:"payload"`
	}
	if err := api.ReadJSON(r, &in); err != nil {
		api.WriteErr(w, err)
		return
	}
	if !slices.Contains(actions.Kinds, in.Kind) && in.Kind != actions.KindPromote {
		api.WriteErr(w, &actions.UserError{Msg: "unknown action kind"})
		return
	}
	a, err := e.Actions.Request(r.Context(), api.P(r).Workspace.ID, in.ItemID, in.Kind, in.Payload, api.By(r))
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	api.WriteJSON(w, http.StatusCreated, a)
}

func (e *Ext) cancelAction(w http.ResponseWriter, r *http.Request) {
	if err := e.Actions.Cancel(r.Context(), api.P(r).Workspace.ID, r.PathValue("id"), api.By(r)); err != nil {
		api.WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (e *Ext) decide(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ActionIDs []string `json:"action_ids"`
		Decision  string   `json:"decision"`
		Note      string   `json:"note"`
	}
	if err := api.ReadJSON(r, &in); err != nil {
		api.WriteErr(w, err)
		return
	}
	p := api.P(r)
	ap, err := e.Actions.Decide(r.Context(), p.Workspace.ID, p.User.ID, p.Device, in.ActionIDs, in.Decision, in.Note)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	api.WriteJSON(w, http.StatusOK, ap)
}

// ---- agents ----

type agentView struct {
	domain.Agent
	Tokens   int    `json:"tokens"`
	Queued   int    `json:"queued"`
	Schedule any    `json:"effective_schedule"`
	MCPURL   string `json:"mcp_url"`
}

func (e *Ext) listAgents(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws := api.P(r).Workspace.ID
	as, err := e.Store.Agents().List(ctx, ws)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	queued, _ := e.Store.Work().List(ctx, ws, []domain.WorkStatus{domain.WorkQueued}, 1000)
	out := []agentView{}
	for _, a := range as {
		ts, _ := e.Store.Tokens().ListByAgent(ctx, a.ID)
		n := 0
		for _, t := range ts {
			if t.RevokedAt.IsZero() && t.Kind != "oauth_refresh" {
				n++
			}
		}
		q := 0
		for _, x := range queued {
			if x.AgentID == a.ID {
				q++
			}
		}
		out = append(out, agentView{Agent: a, Tokens: n, Queued: q, Schedule: e.Inbox.ScheduleFor(ctx, &a), MCPURL: strings.TrimRight(e.PublicURL, "/") + "/mcp"})
	}
	api.WriteJSON(w, http.StatusOK, out)
}

var deliveries = []string{"none", "routine", "fork-comment", "channel"}

func (e *Ext) saveAgent(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws := api.P(r).Workspace
	var in struct {
		Name         string           `json:"name"`
		ClientKind   string           `json:"client_kind"`
		Delivery     string           `json:"delivery"`
		RoutineID    string           `json:"routine_id"`
		RoutineToken *string          `json:"routine_token"` // nil keeps, "" clears
		Schedule     *domain.Schedule `json:"schedule"`
		Default      bool             `json:"default"`
	}
	if err := api.ReadJSON(r, &in); err != nil {
		api.WriteErr(w, err)
		return
	}
	var a *domain.Agent
	if id := r.PathValue("id"); id != "" {
		x, err := e.Store.Agents().Get(ctx, id)
		if err != nil || x.WorkspaceID != ws.ID {
			api.WriteErr(w, store.ErrNotFound)
			return
		}
		a = x
	} else {
		a = &domain.Agent{WorkspaceID: ws.ID}
	}
	if strings.TrimSpace(in.Name) == "" {
		api.WriteErr(w, &actions.UserError{Msg: "name is required"})
		return
	}
	a.Name = strings.TrimSpace(in.Name)
	a.ClientKind = domain.ClientKind(in.ClientKind)
	switch a.ClientKind {
	case domain.ClientClaudeProject, domain.ClientClaudeCodeCloud, domain.ClientClaudeCodeLocal, domain.ClientOther:
	default:
		api.WriteErr(w, &actions.UserError{Msg: "client_kind must be claude-project, claude-code-cloud, claude-code-local or other"})
		return
	}
	if in.Delivery == "" {
		in.Delivery = defaultDelivery(a.ClientKind)
	}
	if !slices.Contains(deliveries, in.Delivery) {
		api.WriteErr(w, &actions.UserError{Msg: "delivery must be one of " + strings.Join(deliveries, ", ")})
		return
	}
	a.Delivery = in.Delivery
	a.RoutineID = strings.TrimSpace(in.RoutineID)
	if a.RoutineID != "" && !strings.HasPrefix(a.RoutineID, "trig_") {
		api.WriteErr(w, &actions.UserError{Msg: "routine_id looks wrong (expected trig_...)"})
		return
	}
	if in.RoutineToken != nil {
		if *in.RoutineToken == "" {
			a.RoutineTokenCipher = nil
		} else {
			c, err := e.Box.Seal([]byte(strings.TrimSpace(*in.RoutineToken)))
			if err != nil {
				api.WriteErr(w, err)
				return
			}
			a.RoutineTokenCipher = c
		}
	}
	a.HasRoutineToken = len(a.RoutineTokenCipher) > 0
	if in.Schedule != nil {
		s := in.Schedule.Normalize()
		a.Schedule = &s
	} else {
		a.Schedule = nil
	}
	var err error
	if a.ID == "" {
		err = e.Store.Agents().Create(ctx, a)
	} else {
		err = e.Store.Agents().Update(ctx, a)
	}
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	if in.Default && ws.Settings.DefaultAgentID != a.ID {
		ws.Settings.DefaultAgentID = a.ID
		if err := e.Store.Workspaces().UpdateSettings(ctx, ws.ID, ws.Settings); err != nil {
			api.WriteErr(w, err)
			return
		}
	}
	e.Bus.Publish(bus.Event{Topic: "settings", WorkspaceID: ws.ID})
	api.WriteJSON(w, http.StatusOK, a)
}

func defaultDelivery(k domain.ClientKind) string {
	switch k {
	case domain.ClientClaudeCodeCloud:
		return "routine"
	case domain.ClientClaudeCodeLocal:
		return "channel"
	default:
		return "none"
	}
}

func (e *Ext) agentFor(r *http.Request) (*domain.Agent, error) {
	a, err := e.Store.Agents().Get(r.Context(), r.PathValue("id"))
	if err != nil || a.WorkspaceID != api.P(r).Workspace.ID {
		return nil, store.ErrNotFound
	}
	return a, nil
}

func (e *Ext) deleteAgent(w http.ResponseWriter, r *http.Request) {
	a, err := e.agentFor(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	ts, _ := e.Store.Tokens().ListByAgent(r.Context(), a.ID)
	for _, t := range ts {
		_ = e.Store.Tokens().Revoke(r.Context(), t.ID, time.Now())
	}
	if err := e.Store.Agents().Delete(r.Context(), a.ID); err != nil {
		api.WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (e *Ext) agentSchedule(w http.ResponseWriter, r *http.Request) {
	a, err := e.agentFor(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	api.WriteJSON(w, http.StatusOK, e.Inbox.Schedule(r.Context(), a))
}

func (e *Ext) listTokens(w http.ResponseWriter, r *http.Request) {
	a, err := e.agentFor(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	ts, err := e.Store.Tokens().ListByAgent(r.Context(), a.ID)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	out := []domain.Token{}
	for _, t := range ts {
		if t.Kind != "oauth_refresh" {
			out = append(out, t)
		}
	}
	api.WriteJSON(w, http.StatusOK, out)
}

func (e *Ext) createToken(w http.ResponseWriter, r *http.Request) {
	a, err := e.agentFor(r)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	var in struct {
		Name       string   `json:"name"`
		Scopes     []string `json:"scopes"`
		ItemFilter []string `json:"item_filter"`
		Days       int      `json:"expires_in_days"`
	}
	if err := api.ReadJSON(r, &in); err != nil {
		api.WriteErr(w, err)
		return
	}
	scopes, err := CheckScopes(in.Scopes)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	raw := secrets.RandomToken("upr_")
	t := &domain.Token{WorkspaceID: a.WorkspaceID, AgentID: a.ID, Name: in.Name, Kind: "static", Hash: secrets.Hash(raw), Scopes: scopes, ItemFilter: in.ItemFilter}
	if in.Days > 0 {
		t.ExpiresAt = time.Now().Add(time.Duration(in.Days) * 24 * time.Hour)
	}
	if err := e.Store.Tokens().Create(r.Context(), t); err != nil {
		api.WriteErr(w, err)
		return
	}
	// the plaintext token is shown exactly once
	api.WriteJSON(w, http.StatusCreated, map[string]any{"token": raw, "info": t})
}

// CheckScopes validates requested scopes; empty means the default set.
func CheckScopes(in []string) ([]string, error) {
	if len(in) == 0 {
		return []string{domain.ScopeItemsRead, domain.ScopeItemsWrite, domain.ScopeActionsRequest}, nil
	}
	var out []string
	for _, s := range in {
		if !slices.Contains(domain.AllScopes, s) {
			return nil, &actions.UserError{Msg: fmt.Sprintf("unknown scope %q", s)}
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (e *Ext) revokeToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	// check the token belongs to this workspace
	as, _ := e.Store.Agents().List(ctx, api.P(r).Workspace.ID)
	for _, a := range as {
		ts, _ := e.Store.Tokens().ListByAgent(ctx, a.ID)
		for _, t := range ts {
			if t.ID == id {
				if err := e.Store.Tokens().Revoke(ctx, id, time.Now()); err != nil {
					api.WriteErr(w, err)
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
	}
	api.WriteErr(w, store.ErrNotFound)
}

// ---- work inbox ----

func (e *Ext) listWork(w http.ResponseWriter, r *http.Request) {
	var st []domain.WorkStatus
	for _, x := range strings.Split(r.URL.Query().Get("status"), ",") {
		if x != "" {
			st = append(st, domain.WorkStatus(x))
		}
	}
	if len(st) == 0 {
		st = []domain.WorkStatus{domain.WorkQueued, domain.WorkClaimed}
	}
	ws, err := e.Store.Work().List(r.Context(), api.P(r).Workspace.ID, st, api.QInt(r, "limit", 200))
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	if ws == nil {
		ws = []domain.WorkItem{}
	}
	api.WriteJSON(w, http.StatusOK, ws)
}

func (e *Ext) dispatch(w http.ResponseWriter, r *http.Request) {
	if err := e.Inbox.Dispatch(r.Context(), api.P(r).Workspace.ID, r.PathValue("id")); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			err = &actions.UserError{Msg: err.Error()}
		}
		api.WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (e *Ext) workDone(w http.ResponseWriter, r *http.Request) {
	wi, err := e.Store.Work().Get(r.Context(), r.PathValue("id"))
	if err != nil || wi.WorkspaceID != api.P(r).Workspace.ID {
		api.WriteErr(w, store.ErrNotFound)
		return
	}
	if err := e.Store.Work().SetStatus(r.Context(), wi.ID, domain.WorkDone); err != nil {
		api.WriteErr(w, err)
		return
	}
	e.Bus.Publish(bus.Event{Topic: "work", WorkspaceID: wi.WorkspaceID, ID: wi.ID, AgentID: wi.AgentID})
	w.WriteHeader(http.StatusNoContent)
}

// ---- pauses ----

// DefaultAwayTemplate is offered when enabling the away notice.
const DefaultAwayTemplate = "Thanks for the review! I'm away until {until} and will follow up when I'm back."

func (e *Ext) listPauses(w http.ResponseWriter, r *http.Request) {
	ps, err := e.Store.Pauses().List(r.Context(), api.P(r).Workspace.ID)
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	if ps == nil {
		ps = []domain.Pause{}
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{"pauses": ps, "default_away_template": DefaultAwayTemplate})
}

func (e *Ext) savePause(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := api.P(r)
	var in domain.Pause
	if err := api.ReadJSON(r, &in); err != nil {
		api.WriteErr(w, err)
		return
	}
	var cur *domain.Pause
	if id := r.PathValue("id"); id != "" {
		ps, _ := e.Store.Pauses().List(ctx, p.Workspace.ID)
		for i := range ps {
			if ps[i].ID == id {
				cur = &ps[i]
			}
		}
		if cur == nil {
			api.WriteErr(w, store.ErrNotFound)
			return
		}
	} else {
		cur = &domain.Pause{WorkspaceID: p.Workspace.ID}
	}
	if in.Start.IsZero() {
		in.Start = time.Now().UTC()
	}
	if !in.End.After(in.Start) {
		api.WriteErr(w, &actions.UserError{Msg: "end must be after start"})
		return
	}
	cur.Start, cur.End, cur.Note = in.Start.UTC(), in.End.UTC(), in.Note
	cur.DailyDigest, cur.AgentsKeepGoing = in.DailyDigest, in.AgentsKeepGoing
	cur.AwayNotice = in.AwayNotice
	if in.AwayNotice {
		tmpl := strings.TrimSpace(in.AwayTemplate)
		if tmpl == "" {
			tmpl = DefaultAwayTemplate
		}
		if len(tmpl) > 1000 {
			api.WriteErr(w, &actions.UserError{Msg: "away template is too long"})
			return
		}
		// saving the pause is the developer's approval of this exact text
		if tmpl != cur.AwayTemplate || cur.AwayApprovedBy == "" {
			cur.AwayTemplate = tmpl
			cur.AwayTemplateHash = actions.TextHash(tmpl)
			cur.AwayApprovedBy = p.User.ID
		}
	} else {
		cur.AwayTemplate, cur.AwayTemplateHash, cur.AwayApprovedBy = "", "", ""
	}
	var err error
	if cur.ID == "" {
		err = e.Store.Pauses().Create(ctx, cur)
	} else {
		err = e.Store.Pauses().Update(ctx, cur)
	}
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	e.audit(ctx, p.Workspace.ID, "pause.saved", map[string]any{"pause": cur.ID, "by": api.By(r), "start": cur.Start, "end": cur.End, "away_notice": cur.AwayNotice, "template": cur.AwayTemplateHash})
	e.Inbox.ScheduleChanged(ctx, p.Workspace.ID)
	e.Bus.Publish(bus.Event{Topic: "settings", WorkspaceID: p.Workspace.ID})
	api.WriteJSON(w, http.StatusOK, cur)
}

func (e *Ext) deletePause(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws := api.P(r).Workspace.ID
	ps, _ := e.Store.Pauses().List(ctx, ws)
	if !slices.ContainsFunc(ps, func(p domain.Pause) bool { return p.ID == r.PathValue("id") }) {
		api.WriteErr(w, store.ErrNotFound)
		return
	}
	if err := e.Store.Pauses().Delete(ctx, r.PathValue("id")); err != nil {
		api.WriteErr(w, err)
		return
	}
	e.audit(ctx, ws, "pause.deleted", map[string]any{"pause": r.PathValue("id"), "by": api.By(r)})
	e.Inbox.ScheduleChanged(ctx, ws)
	e.Bus.Publish(bus.Event{Topic: "settings", WorkspaceID: ws})
	w.WriteHeader(http.StatusNoContent)
}

func (e *Ext) audit(ctx context.Context, ws, typ string, payload any) {
	b, _ := json.Marshal(payload)
	_, _ = e.Store.Events().Append(ctx, &domain.Event{WorkspaceID: ws, Source: "dashboard", Type: typ, Payload: b})
}

// ---- bearer endpoints for agents ----

func (e *Ext) bearer(w http.ResponseWriter, r *http.Request) (*domain.Token, *domain.Agent, bool) {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="upstreamr"`)
		api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "bearer token required"})
		return nil, nil, false
	}
	t, err := mcpserver.Lookup(r.Context(), e.Store, strings.TrimSpace(raw))
	if err != nil || !t.HasScope(domain.ScopeItemsRead) {
		api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
		return nil, nil, false
	}
	a, err := e.Store.Agents().Get(r.Context(), t.AgentID)
	if err != nil {
		api.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "agent not found"})
		return nil, nil, false
	}
	return t, a, true
}

func (e *Ext) agentWork(w http.ResponseWriter, r *http.Request) {
	_, a, ok := e.bearer(w, r)
	if !ok {
		return
	}
	b, err := e.Inbox.Next(r.Context(), a, time.Duration(api.QInt(r, "wait", 0))*time.Second, api.QInt(r, "limit", 20))
	if err != nil {
		api.WriteErr(w, err)
		return
	}
	api.WriteJSON(w, http.StatusOK, b)
}

func (e *Ext) agentWorkDone(w http.ResponseWriter, r *http.Request) {
	_, a, ok := e.bearer(w, r)
	if !ok {
		return
	}
	if err := e.Inbox.Complete(r.Context(), a, r.PathValue("id")); err != nil {
		api.WriteErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// agentStream is a server-sent event stream of the agent's ready work,
// used by `upstreamr channel`. Each event carries claimed work items; the
// shim forwards them into the running Claude Code session.
func (e *Ext) agentStream(w http.ResponseWriter, r *http.Request) {
	_, a, ok := e.bearer(w, r)
	if !ok {
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		api.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprint(w, ": upstreamr agent stream\n\n")
	fl.Flush()
	events, cancel := e.Bus.Subscribe()
	defer cancel()
	ctx := r.Context()
	keep := time.NewTicker(25 * time.Second)
	defer keep.Stop()
	poll := time.NewTicker(30 * time.Second)
	defer poll.Stop()
	send := func() bool {
		b, err := e.Inbox.Next(ctx, a, 0, 20)
		if err != nil {
			return false
		}
		for _, wi := range b.Items {
			_ = e.Store.Work().MarkDelivered(ctx, wi.ID, "channel", "", time.Now())
			data, _ := json.Marshal(wi)
			if _, err := fmt.Fprintf(w, "event: work\nid: %s\ndata: %s\n\n", wi.ID, data); err != nil {
				return false
			}
		}
		fl.Flush()
		return true
	}
	if !send() {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if ev.Topic == "work" && ev.AgentID == a.ID && !send() {
				return
			}
		case <-poll.C:
			if !send() {
				return
			}
		case <-keep.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
