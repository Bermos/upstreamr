// Package inbox implements the per-agent work inbox (design section 11.2)
// with the check schedule, pauses and away notices of section 11.3, and the
// push adapters that only speed delivery up: routine fire, fork comment and
// channel. The inbox in the store is always the source of truth.
package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Bermos/upstreamr/internal/actions"
	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/secrets"
	"github.com/Bermos/upstreamr/internal/store"
)

// Reasons with special meaning.
const (
	ReasonScheduleChanged = "schedule_changed"
)

// ClaimTimeout is how long a pulled work item stays claimed before it is
// queued again if the agent never completes it.
const ClaimTimeout = 2 * time.Hour

// Inbox routes signals to agents and delivers work items.
type Inbox struct {
	Store   store.Store
	Bus     *bus.Bus
	Box     *secrets.Box
	Actions *actions.Service
	Log     *slog.Logger
	// RoutineURL is the base URL of the routine fire API.
	RoutineURL string
	HTTP       *http.Client
	// Now is replaceable in tests.
	Now func() time.Time

	mu         sync.Mutex
	lastFire   map[string]time.Time
	kick       chan struct{}
	MinFireGap time.Duration
}

// New creates an inbox.
func New(s store.Store, b *bus.Bus, box *secrets.Box, act *actions.Service, log *slog.Logger) *Inbox {
	return &Inbox{
		Store: s, Bus: b, Box: box, Actions: act, Log: log,
		RoutineURL: "https://api.anthropic.com/v1/claude_code/routines",
		HTTP:       &http.Client{Timeout: 30 * time.Second},
		Now:        time.Now,
		lastFire:   map[string]time.Time{},
		kick:       make(chan struct{}, 1),
		MinFireGap: 5 * time.Minute,
	}
}

// ---- routing ----

// AgentFor picks the agent that should hear about an item: the lease
// holder, then the item's owner, then the workspace default, then the only
// agent if there is exactly one.
func (in *Inbox) AgentFor(ctx context.Context, ws, itemID string) (*domain.Agent, error) {
	now := in.Now()
	if itemID != "" {
		if l, err := in.Store.Sessions().Lease(ctx, itemID, now); err == nil && l.AgentID != "" {
			if a, err := in.Store.Agents().Get(ctx, l.AgentID); err == nil {
				return a, nil
			}
		}
		if it, err := in.Store.Items().Get(ctx, itemID); err == nil && it.OwnerAgentID != "" {
			if a, err := in.Store.Agents().Get(ctx, it.OwnerAgentID); err == nil {
				return a, nil
			}
		}
	}
	w, err := in.Store.Workspaces().Get(ctx, ws)
	if err != nil {
		return nil, err
	}
	if w.Settings.DefaultAgentID != "" {
		if a, err := in.Store.Agents().Get(ctx, w.Settings.DefaultAgentID); err == nil {
			return a, nil
		}
	}
	as, err := in.Store.Agents().List(ctx, ws)
	if err != nil {
		return nil, err
	}
	if len(as) == 1 {
		return &as[0], nil
	}
	return nil, store.ErrNotFound
}

// Signal implements tracker.Signaler: it queues a work item, debounced per
// item, and handles away notices during a pause.
func (in *Inbox) Signal(ctx context.Context, ws, itemID, reason string, details []string, urgent bool) {
	in.awayNotices(ctx, ws, itemID, reason, details)
	a, err := in.AgentFor(ctx, ws, itemID)
	if err != nil {
		in.Log.Debug("no agent for signal", "item", itemID, "reason", reason)
		return
	}
	w, err := in.Store.Workspaces().Get(ctx, ws)
	if err != nil {
		return
	}
	ready := in.Now().UTC()
	if !urgent {
		d := time.Duration(w.Settings.DebounceSeconds) * time.Second
		ready = ready.Add(d)
	}
	wi, err := in.Store.Work().Enqueue(ctx, &domain.WorkItem{WorkspaceID: ws, AgentID: a.ID, ItemID: itemID, Reason: reason, Details: details, Urgent: urgent, ReadyAt: ready})
	if err != nil {
		in.Log.Warn("enqueue work", "err", err)
		return
	}
	in.Bus.Publish(bus.Event{Topic: "work", WorkspaceID: ws, ID: wi.ID, AgentID: a.ID})
	in.Kick()
}

// Notify has the signature actions.Service.Notify expects.
func (in *Inbox) Notify(ctx context.Context, ws, itemID, reason string, details []string, urgent bool) {
	if itemID == "" {
		return
	}
	in.Signal(ctx, ws, itemID, reason, details, urgent)
}

// ScheduleChanged queues one schedule_changed work item for every pull
// agent so Claude Projects re-sync their scheduled tasks.
func (in *Inbox) ScheduleChanged(ctx context.Context, ws string) {
	as, err := in.Store.Agents().List(ctx, ws)
	if err != nil {
		return
	}
	queued, _ := in.Store.Work().List(ctx, ws, []domain.WorkStatus{domain.WorkQueued}, 500)
	for _, a := range as {
		if a.Delivery != "" && a.Delivery != "none" {
			continue
		}
		dup := slices.ContainsFunc(queued, func(w domain.WorkItem) bool { return w.AgentID == a.ID && w.Reason == ReasonScheduleChanged })
		if dup {
			continue
		}
		wi, err := in.Store.Work().Enqueue(ctx, &domain.WorkItem{WorkspaceID: ws, AgentID: a.ID, Reason: ReasonScheduleChanged, Details: []string{"call get_check_schedule and update your scheduled tasks"}, Urgent: true, ReadyAt: in.Now().UTC()})
		if err == nil {
			in.Bus.Publish(bus.Event{Topic: "work", WorkspaceID: ws, ID: wi.ID, AgentID: a.ID})
		}
	}
}

// ---- schedule ----

// ScheduleFor returns the effective schedule of an agent.
func (in *Inbox) ScheduleFor(ctx context.Context, a *domain.Agent) domain.Schedule {
	if a.Schedule != nil {
		return a.Schedule.Normalize()
	}
	w, err := in.Store.Workspaces().Get(ctx, a.WorkspaceID)
	if err != nil {
		return domain.DefaultSchedule()
	}
	return w.Settings.Schedule.Normalize()
}

// AwayUntil returns the end of the active pause, or zero.
func (in *Inbox) AwayUntil(ctx context.Context, ws string) time.Time {
	p, err := in.Store.Pauses().Active(ctx, ws, in.Now())
	if err != nil || p == nil {
		return time.Time{}
	}
	return p.End
}

// CheckSchedule is what get_check_schedule returns.
type CheckSchedule struct {
	TimeZone     string             `json:"time_zone"`
	Crons        []domain.CronEntry `json:"crons"`
	Schedule     domain.Schedule    `json:"schedule"`
	Pauses       []PauseWindow      `json:"pauses"`
	InWorkingNow bool               `json:"in_working_hours_now"`
	Note         string             `json:"note"`
}

// PauseWindow is a pause as agents see it.
type PauseWindow struct {
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Note        string    `json:"note,omitempty"`
	DailyDigest bool      `json:"daily_digest"`
}

// Schedule renders the check schedule for an agent.
func (in *Inbox) Schedule(ctx context.Context, a *domain.Agent) CheckSchedule {
	s := in.ScheduleFor(ctx, a)
	cs := CheckSchedule{TimeZone: s.TimeZone, Crons: s.Crons(), Schedule: s, InWorkingNow: s.InWorkingHours(in.Now()),
		Note: "Create one scheduled task per cron entry (in the given time zone) that calls next_work_items. Off-hours checks only return urgent work; during a pause checks return nothing unless a daily digest is enabled."}
	ps, _ := in.Store.Pauses().List(ctx, a.WorkspaceID)
	now := in.Now()
	for _, p := range ps {
		if p.End.After(now) {
			cs.Pauses = append(cs.Pauses, PauseWindow{Start: p.Start, End: p.End, Note: p.Note, DailyDigest: p.DailyDigest})
		}
	}
	return cs
}

// mode decides what a check may return right now.
type mode int

const (
	modeNone mode = iota
	modeUrgent
	modeAll
)

func (in *Inbox) checkMode(ctx context.Context, a *domain.Agent) (mode, string) {
	now := in.Now()
	if p, err := in.Store.Pauses().Active(ctx, a.WorkspaceID, now); err == nil && p != nil {
		if p.DailyDigest && in.digestDue(ctx, a.ID, now) {
			return modeAll, "daily digest during pause"
		}
		return modeNone, "developer is away until " + p.End.Format(time.RFC3339)
	}
	if in.ScheduleFor(ctx, a).InWorkingHours(now) {
		return modeAll, ""
	}
	return modeUrgent, "outside working hours: only urgent work is returned"
}

func (in *Inbox) digestDue(ctx context.Context, agentID string, now time.Time) bool {
	st, err := in.Store.Sync().Get(ctx, "digest:"+agentID)
	if err != nil {
		return true
	}
	last, err := time.Parse(time.RFC3339, st.Cursor)
	return err != nil || now.Sub(last) >= 23*time.Hour
}

func (in *Inbox) markDigest(ctx context.Context, agentID string, now time.Time) {
	_ = in.Store.Sync().Put(ctx, &domain.SyncState{Key: "digest:" + agentID, Cursor: now.UTC().Format(time.RFC3339)})
}

// ---- pull ----

// Batch is what next_work_items returns.
type Batch struct {
	Items []domain.WorkItem `json:"items"`
	Note  string            `json:"note,omitempty"`
	// DeveloperAwayUntil is set during a pause.
	DeveloperAwayUntil *time.Time `json:"developer_away_until,omitempty"`
}

// Next returns ready work for an agent, waiting up to wait for new work
// when the inbox is empty. Returned items are claimed until completed or
// until ClaimTimeout passes.
func (in *Inbox) Next(ctx context.Context, a *domain.Agent, wait time.Duration, limit int) (*Batch, error) {
	if wait > 50*time.Second {
		wait = 50 * time.Second
	}
	if limit <= 0 || limit > 20 {
		limit = 20
	}
	var events <-chan bus.Event
	if wait > 0 {
		ch, cancel := in.Bus.Subscribe()
		defer cancel()
		events = ch
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		b, err := in.take(ctx, a, limit)
		if err != nil || len(b.Items) > 0 || wait <= 0 {
			return b, err
		}
		// the earliest debounced item may become ready while we wait
		tick := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			tick.Stop()
			return b, nil
		case <-deadline.C:
			tick.Stop()
			return b, nil
		case e, ok := <-events:
			tick.Stop()
			if !ok {
				return b, nil
			}
			_ = e
		case <-tick.C:
		}
	}
}

func (in *Inbox) take(ctx context.Context, a *domain.Agent, limit int) (*Batch, error) {
	now := in.Now()
	b := &Batch{Items: []domain.WorkItem{}}
	if until := in.AwayUntil(ctx, a.WorkspaceID); !until.IsZero() {
		b.DeveloperAwayUntil = &until
	}
	m, note := in.checkMode(ctx, a)
	b.Note = note
	if m == modeNone {
		return b, nil
	}
	ws, err := in.Store.Work().Ready(ctx, a.ID, now, m == modeUrgent, limit)
	if err != nil {
		return nil, err
	}
	for _, w := range ws {
		// a lease held by another agent defers delivery
		if w.ItemID != "" {
			if l, err := in.Store.Sessions().Lease(ctx, w.ItemID, now); err == nil && l.AgentID != a.ID {
				continue
			}
		}
		if err := in.Store.Work().SetStatus(ctx, w.ID, domain.WorkClaimed); err != nil {
			continue
		}
		_ = in.Store.Work().MarkDelivered(ctx, w.ID, "pull", "", now)
		w.Status = domain.WorkClaimed
		b.Items = append(b.Items, w)
	}
	if len(b.Items) > 0 && note == "daily digest during pause" {
		in.markDigest(ctx, a.ID, now)
	}
	_ = in.Store.Agents().Touch(ctx, a.ID, now)
	if len(b.Items) > 0 {
		in.Bus.Publish(bus.Event{Topic: "work", WorkspaceID: a.WorkspaceID, AgentID: a.ID})
	}
	return b, nil
}

// Complete marks a work item done.
func (in *Inbox) Complete(ctx context.Context, a *domain.Agent, id string) error {
	w, err := in.Store.Work().Get(ctx, id)
	if err != nil || w.AgentID != a.ID {
		return store.ErrNotFound
	}
	if err := in.Store.Work().SetStatus(ctx, id, domain.WorkDone); err != nil {
		return err
	}
	in.Bus.Publish(bus.Event{Topic: "work", WorkspaceID: w.WorkspaceID, ID: id, AgentID: a.ID})
	return nil
}

// ---- push ----

// Kick wakes the push loop.
func (in *Inbox) Kick() {
	select {
	case in.kick <- struct{}{}:
	default:
	}
}

// Run is the push worker: it fires push adapters for ready work and puts
// stale claims back in the queue.
func (in *Inbox) Run(ctx context.Context) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	for {
		in.pushReady(ctx)
		in.reapClaims(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-in.kick:
			// let a burst of signals settle
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}

func (in *Inbox) pushReady(ctx context.Context) {
	now := in.Now()
	items, err := in.Store.Work().PendingPush(ctx, now)
	if err != nil {
		return
	}
	byAgent := map[string][]domain.WorkItem{}
	for _, w := range items {
		byAgent[w.AgentID] = append(byAgent[w.AgentID], w)
	}
	for agentID, ws := range byAgent {
		a, err := in.Store.Agents().Get(ctx, agentID)
		if err != nil {
			continue
		}
		switch a.Delivery {
		case "routine", "fork-comment":
		default:
			continue // pull and channel agents fetch work themselves
		}
		m, _ := in.checkMode(ctx, a)
		if m == modeNone {
			continue
		}
		var send []domain.WorkItem
		for _, w := range ws {
			if m == modeUrgent && !w.Urgent {
				continue
			}
			if w.ItemID != "" {
				if l, err := in.Store.Sessions().Lease(ctx, w.ItemID, now); err == nil && l.AgentID != "" {
					continue // someone is on it; the lease holder pulls on its own
				}
			}
			send = append(send, w)
		}
		if len(send) == 0 {
			continue
		}
		if err := in.push(ctx, a, send, false); err != nil {
			in.Log.Warn("push work", "agent", a.ID, "via", a.Delivery, "err", err)
		}
	}
}

// ErrRateLimited means a routine was fired too recently.
var ErrRateLimited = errors.New("routine fired recently; work stays queued")

func (in *Inbox) push(ctx context.Context, a *domain.Agent, ws []domain.WorkItem, force bool) error {
	switch a.Delivery {
	case "routine":
		in.mu.Lock()
		last := in.lastFire[a.ID]
		if !force && in.Now().Sub(last) < in.MinFireGap {
			in.mu.Unlock()
			return nil // coalesce: the next loop picks these up together
		}
		in.lastFire[a.ID] = in.Now()
		in.mu.Unlock()
		ids := make([]string, len(ws))
		for i, w := range ws {
			ids[i] = w.ID
		}
		url, err := in.fireRoutine(ctx, a, ids)
		if err != nil {
			return err
		}
		for _, w := range ws {
			_ = in.Store.Work().MarkDelivered(ctx, w.ID, "routine", url, in.Now())
			in.audit(ctx, a.WorkspaceID, w.ItemID, "work.delivered", map[string]any{"work": w.ID, "via": "routine", "session": url})
		}
	case "fork-comment":
		for _, w := range ws {
			url, err := in.forkComment(ctx, a, w)
			if err != nil {
				in.Log.Warn("fork comment", "work", w.ID, "err", err)
				continue
			}
			_ = in.Store.Work().MarkDelivered(ctx, w.ID, "fork-comment", url, in.Now())
		}
	case "channel":
		// the channel shim streams work itself; dispatch only nudges it
		for _, w := range ws {
			in.Bus.Publish(bus.Event{Topic: "work", WorkspaceID: a.WorkspaceID, ID: w.ID, AgentID: a.ID})
		}
	default:
		return fmt.Errorf("agent %s pulls its work (delivery %q); nothing to push", a.Name, a.Delivery)
	}
	in.Bus.Publish(bus.Event{Topic: "work", WorkspaceID: a.WorkspaceID, AgentID: a.ID})
	return nil
}

// Dispatch pushes one work item now, ignoring schedule and rate limits.
func (in *Inbox) Dispatch(ctx context.Context, ws, workID string) error {
	w, err := in.Store.Work().Get(ctx, workID)
	if err != nil || w.WorkspaceID != ws {
		return store.ErrNotFound
	}
	a, err := in.Store.Agents().Get(ctx, w.AgentID)
	if err != nil {
		return err
	}
	return in.push(ctx, a, []domain.WorkItem{*w}, true)
}

// FireText is the opaque routine text: only work item ids, never content.
func FireText(ids []string) string {
	return "upstreamr work items: " + strings.Join(ids, ", ") + "\n\nFetch each with the upstreamr MCP tools (next_work_items, get_item) and handle it. Queue anything outward with request_action, then call complete_work_item."
}

func (in *Inbox) fireRoutine(ctx context.Context, a *domain.Agent, ids []string) (string, error) {
	if a.RoutineID == "" || len(a.RoutineTokenCipher) == 0 {
		return "", errors.New("routine id or token not configured")
	}
	tok, err := in.Box.Open(a.RoutineTokenCipher)
	if err != nil {
		return "", fmt.Errorf("decrypt routine token: %w", err)
	}
	body, _ := json.Marshal(map[string]string{"text": FireText(ids)})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(in.RoutineURL, "/")+"/"+a.RoutineID+"/fire", strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+string(tok))
	req.Header.Set("anthropic-version", "2026-10-21")
	req.Header.Set("anthropic-beta", "experimental-cc-routine-2026-04-01")
	req.Header.Set("Content-Type", "application/json")
	resp, err := in.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		SessionURL string `json:"claude_code_session_url"`
		Error      *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&out)
	if resp.StatusCode/100 != 2 {
		msg := resp.Status
		if out.Error != nil && out.Error.Message != "" {
			msg += ": " + out.Error.Message
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			return "", fmt.Errorf("%w (%s)", ErrRateLimited, msg)
		}
		return "", fmt.Errorf("routine fire: %s", msg)
	}
	return out.SessionURL, nil
}

func (in *Inbox) forkComment(ctx context.Context, a *domain.Agent, w domain.WorkItem) (string, error) {
	if w.ItemID == "" || in.Actions == nil {
		return "", errors.New("fork-comment needs an item")
	}
	ls, err := in.Store.Landings().ListByItem(ctx, w.ItemID)
	if err != nil {
		return "", err
	}
	var target *domain.Landing
	for i := range ls {
		l := &ls[i]
		if l.Side != domain.SideFork {
			continue
		}
		if target == nil || (l.State.IsOpen() && !target.State.IsOpen()) {
			target = l
		}
	}
	if target == nil {
		return "", errors.New("item has no fork PR or issue to comment on")
	}
	r, err := in.Store.Repos().Get(ctx, target.RepoID)
	if err != nil {
		return "", err
	}
	body := fmt.Sprintf("upstreamr: new work for this item (%s). Work item `%s`; fetch it with the upstreamr MCP tools.", w.Reason, w.ID)
	act, err := in.Actions.Request(ctx, w.WorkspaceID, w.ItemID, actions.KindForkComment, actions.Payload{Repo: r.FullName, Number: target.Number, Body: body}, "system:inbox")
	if err != nil {
		return "", err
	}
	return act.ResultURL, nil
}

func (in *Inbox) reapClaims(ctx context.Context) {
	wss, err := in.Store.Workspaces().List(ctx)
	if err != nil {
		return
	}
	now := in.Now()
	for _, w := range wss {
		claimed, err := in.Store.Work().List(ctx, w.ID, []domain.WorkStatus{domain.WorkClaimed}, 500)
		if err != nil {
			continue
		}
		for _, c := range claimed {
			if now.Sub(c.UpdatedAt) > ClaimTimeout {
				if err := in.Store.Work().Requeue(ctx, c.ID, now); err == nil {
					in.audit(ctx, w.ID, c.ItemID, "work.requeued", map[string]any{"work": c.ID, "reason": "claim timed out"})
				}
			}
		}
	}
}

// ---- away notices ----

func (in *Inbox) awayNotices(ctx context.Context, ws, itemID, reason string, details []string) {
	if in.Actions == nil || itemID == "" {
		return
	}
	if reason != "upstream feedback" && reason != "issue comment" {
		return
	}
	p, err := in.Store.Pauses().Active(ctx, ws, in.Now())
	if err != nil || p == nil || !p.AwayNotice || p.AwayApprovedBy == "" {
		return
	}
	w, err := in.Store.Workspaces().Get(ctx, ws)
	if err != nil {
		return
	}
	loc := w.Settings.Schedule.Normalize().Location()
	seen := map[string]bool{}
	for _, fid := range details {
		f, err := in.Store.Feedback().Get(ctx, fid)
		if err != nil || f.LandingID == "" || seen[f.LandingID] || f.SourceKind == "check" {
			continue
		}
		seen[f.LandingID] = true
		l, err := in.Store.Landings().Get(ctx, f.LandingID)
		if err != nil || l.Side != domain.SideUpstream || !l.State.IsOpen() {
			continue
		}
		r, err := in.Store.Repos().Get(ctx, l.RepoID)
		if err != nil {
			continue
		}
		// at most once per landing per pause
		ok, err := in.Store.Events().Append(ctx, &domain.Event{WorkspaceID: ws, Source: "inbox", Type: "away.reserved", ItemID: itemID, DedupKey: "away:" + p.ID + ":" + l.ID, Payload: json.RawMessage(`{}`)})
		if err != nil || !ok {
			continue
		}
		if _, err := in.Actions.RequestAway(ctx, ws, itemID, r.FullName, l.Number, p, loc); err != nil {
			in.Log.Warn("away notice", "landing", l.ID, "err", err)
		}
	}
}

func (in *Inbox) audit(ctx context.Context, ws, itemID, typ string, payload any) {
	b, _ := json.Marshal(payload)
	_, _ = in.Store.Events().Append(ctx, &domain.Event{WorkspaceID: ws, Source: "inbox", Type: typ, ItemID: itemID, Payload: b})
}
