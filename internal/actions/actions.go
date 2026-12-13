// Package actions queues outward actions, binds approvals to the exact
// content (design section 10) and executes approved actions. Only the
// executor reads the developer's GitHub credential.
package actions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/creds"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/forge/github"
	"github.com/Bermos/upstreamr/internal/store"
	"github.com/Bermos/upstreamr/internal/tracker"
)

// Action kinds.
const (
	KindOpenPR      = "upstream.open_pr"
	KindOpenIssue   = "upstream.open_issue"
	KindComment     = "upstream.comment"
	KindReplyReview = "upstream.reply_review"
	KindUpdate      = "upstream.update"
	KindClose       = "upstream.close"
	KindAwayReply   = "upstream.away_reply"
	KindInclude     = "integration.include"
	KindExclude     = "integration.exclude"
	KindPromote     = "integration.promote"
	KindDrop        = "item.drop"
	KindForkComment = "fork.comment"
)

// TierOf returns the approval tier of a kind.
func TierOf(kind string) domain.Tier {
	switch {
	case strings.HasPrefix(kind, "upstream."):
		return domain.TierRed
	case strings.HasPrefix(kind, "integration."), kind == KindDrop:
		return domain.TierAmber
	default:
		return domain.TierGreen
	}
}

// Kinds lists the kinds agents may request.
var Kinds = []string{KindOpenPR, KindOpenIssue, KindComment, KindReplyReview, KindUpdate, KindClose, KindInclude, KindExclude, KindDrop, KindForkComment}

// Payload is the union of action payload fields. Canonical JSON omits
// empty fields and sorts keys, so equal content always hashes the same.
type Payload struct {
	Repo        string   `json:"repo,omitempty"`
	Number      int      `json:"number,omitempty"`
	Head        string   `json:"head,omitempty"`
	HeadSHA     string   `json:"head_sha,omitempty"`
	Base        string   `json:"base,omitempty"`
	Title       string   `json:"title,omitempty"`
	Body        string   `json:"body,omitempty"`
	Draft       bool     `json:"draft,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	CommentID   int64    `json:"comment_id,omitempty"`
	State       string   `json:"state,omitempty"`
	StateReason string   `json:"state_reason,omitempty"`
	TargetID    string   `json:"target_id,omitempty"`
	ChangeID    string   `json:"change_id,omitempty"`
	Position    int      `json:"position,omitempty"`
	BuildID     string   `json:"build_id,omitempty"`
	SHA         string   `json:"sha,omitempty"`
}

// Canonical returns canonical JSON for a payload.
func Canonical(p Payload) ([]byte, error) {
	b, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	// round-trip through a map so keys are sorted
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return json.Marshal(m)
}

// Hash is SHA-256 over kind and canonical payload.
func Hash(kind string, canonical []byte) string {
	h := sha256.New()
	h.Write([]byte(kind))
	h.Write([]byte{'\n'})
	h.Write(canonical)
	return hex.EncodeToString(h.Sum(nil))
}

// TextHash hashes a text (away templates).
func TextHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// UserError is a validation error shown to the requester.
type UserError struct{ Msg string }

func (e *UserError) Error() string     { return e.Msg }
func (e *UserError) UserError() string { return e.Msg }

func userErr(format string, a ...any) error { return &UserError{Msg: fmt.Sprintf(format, a...)} }

// Executor runs one action kind.
type Executor func(ctx context.Context, s *Service, a *domain.Action, p Payload) (resultURL string, err error)

// Service implements requests, approvals and execution.
type Service struct {
	Store   store.Store
	Creds   *creds.Provider
	Tracker *tracker.Tracker
	Bus     *bus.Bus
	Log     *slog.Logger
	// Notify tells the owning agent about an outcome (set by the inbox).
	Notify func(ctx context.Context, ws, itemID, reason string, details []string, urgent bool)

	mu        sync.Mutex
	executors map[string]Executor
	kick      chan struct{}
	limiter   map[string][]time.Time
}

// New creates the service with the built-in executors.
func New(s store.Store, cp *creds.Provider, tr *tracker.Tracker, b *bus.Bus, log *slog.Logger) *Service {
	svc := &Service{Store: s, Creds: cp, Tracker: tr, Bus: b, Log: log, kick: make(chan struct{}, 1), limiter: map[string][]time.Time{}, executors: map[string]Executor{}}
	svc.Notify = func(context.Context, string, string, string, []string, bool) {}
	svc.Register(KindOpenPR, execOpenPR)
	svc.Register(KindOpenIssue, execOpenIssue)
	svc.Register(KindComment, execComment)
	svc.Register(KindAwayReply, execComment)
	svc.Register(KindForkComment, execComment)
	svc.Register(KindReplyReview, execReplyReview)
	svc.Register(KindUpdate, execUpdate)
	svc.Register(KindClose, execClose)
	svc.Register(KindInclude, execInclude)
	svc.Register(KindExclude, execExclude)
	svc.Register(KindDrop, execDrop)
	return svc
}

// Register adds or replaces an executor (L3 registers integration.promote).
func (s *Service) Register(kind string, fn Executor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.executors[kind] = fn
}

// Request validates and queues an action. Green actions and amber actions
// that pass policy are approved automatically; red actions always wait for
// the developer.
func (s *Service) Request(ctx context.Context, ws, itemID, kind string, p Payload, requestedBy string) (*domain.Action, error) {
	if !s.allow(requestedBy) {
		return nil, userErr("rate limit: too many action requests in the last hour")
	}
	tier := TierOf(kind)
	if _, ok := s.executors[kind]; !ok {
		return nil, userErr("unknown action kind %q (want one of %s)", kind, strings.Join(Kinds, ", "))
	}
	var item *domain.Item
	if itemID != "" {
		it, err := s.Store.Items().Get(ctx, itemID)
		if err != nil || it.WorkspaceID != ws {
			return nil, userErr("item %s not found", itemID)
		}
		item = it
	}
	if err := s.normalize(ctx, ws, item, kind, &p); err != nil {
		return nil, err
	}
	canon, err := Canonical(p)
	if err != nil {
		return nil, err
	}
	if len(canon) > 256<<10 {
		return nil, userErr("payload too large")
	}
	a := &domain.Action{WorkspaceID: ws, ItemID: itemID, Kind: kind, Tier: tier, Payload: canon, ContentHash: Hash(kind, canon), Status: domain.ActionPending, RequestedBy: requestedBy}
	// an identical pending request is returned instead of duplicated
	pending, err := s.Store.Actions().List(ctx, store.ActionFilter{WorkspaceID: ws, ItemID: itemID, Status: []domain.ActionStatus{domain.ActionPending, domain.ActionApproved}})
	if err != nil {
		return nil, err
	}
	for _, x := range pending {
		if x.ContentHash == a.ContentHash {
			return &x, nil
		}
	}
	if err := s.Store.Actions().Create(ctx, a); err != nil {
		return nil, err
	}
	s.audit(ctx, ws, itemID, "action.requested", map[string]any{"action": a.ID, "kind": kind, "tier": tier, "hash": a.ContentHash, "by": requestedBy})
	switch tier {
	case domain.TierGreen:
		if err := s.autoApprove(ctx, a, "auto: green"); err != nil {
			return nil, err
		}
	case domain.TierAmber:
		if ok, why := s.amberPolicy(ctx, ws, item, kind); ok {
			if err := s.autoApprove(ctx, a, "policy: "+why); err != nil {
				return nil, err
			}
		}
	}
	if itemID != "" {
		_ = s.Tracker.Recompute(ctx, itemID)
	}
	s.Bus.Publish(bus.Event{Topic: "action", WorkspaceID: ws, ID: a.ID})
	return s.Store.Actions().Get(ctx, a.ID)
}

func (s *Service) allow(who string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var keep []time.Time
	for _, t := range s.limiter[who] {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if len(keep) >= 120 {
		s.limiter[who] = keep
		return false
	}
	s.limiter[who] = append(keep, now)
	return true
}

// normalize validates a payload and fills in what the executor will check.
func (s *Service) normalize(ctx context.Context, ws string, item *domain.Item, kind string, p *Payload) error {
	upstreamRepo := func() (*domain.Repo, error) {
		if p.Repo == "" && item != nil {
			// default: the upstream of the item's fork landing, or its upstream landing
			ls, _ := s.Store.Landings().ListByItem(ctx, item.ID)
			for _, l := range ls {
				r, err := s.Store.Repos().Get(ctx, l.RepoID)
				if err != nil {
					continue
				}
				if r.Role == domain.RoleUpstream {
					p.Repo = r.FullName
					if p.Number == 0 && kind != KindOpenPR && kind != KindOpenIssue {
						p.Number = l.Number
					}
					break
				}
				if r.UpstreamRepoID != "" {
					if up, err := s.Store.Repos().Get(ctx, r.UpstreamRepoID); err == nil {
						p.Repo = up.FullName
					}
				}
			}
		}
		if p.Repo == "" {
			return nil, userErr("repo is required")
		}
		r, err := s.Store.Repos().GetByName(ctx, ws, p.Repo)
		if err != nil {
			return nil, userErr("repo %s is not watched by upstreamr", p.Repo)
		}
		p.Repo = r.FullName
		return r, nil
	}
	switch kind {
	case KindOpenPR:
		r, err := upstreamRepo()
		if err != nil {
			return err
		}
		if r.Role != domain.RoleUpstream {
			return userErr("%s is not an upstream repo", r.FullName)
		}
		if p.Title == "" {
			return userErr("title is required")
		}
		if p.Base == "" {
			p.Base = r.DefaultBranch
		}
		if p.Head == "" && item != nil {
			ls, _ := s.Store.Landings().ListByItem(ctx, item.ID)
			for _, l := range ls {
				if l.Side == domain.SideFork && l.Kind == domain.LandingPR && l.HeadRepo != "" {
					owner, _, _ := strings.Cut(l.HeadRepo, "/")
					p.Head = owner + ":" + l.HeadRef
					if p.HeadSHA == "" {
						p.HeadSHA = l.HeadSHA
					}
					break
				}
			}
		}
		if !strings.Contains(p.Head, ":") {
			return userErr("head must be owner:branch (it is filled from the item's fork PR when omitted)")
		}
		if p.HeadSHA == "" {
			return userErr("head_sha is required so the approval binds to exact code")
		}
		p.Number = 0
	case KindOpenIssue:
		r, err := upstreamRepo()
		if err != nil {
			return err
		}
		if r.Role != domain.RoleUpstream {
			return userErr("%s is not an upstream repo", r.FullName)
		}
		if p.Title == "" {
			return userErr("title is required")
		}
		p.Number = 0
	case KindComment, KindAwayReply, KindForkComment:
		r, err := upstreamRepo()
		if err != nil {
			return err
		}
		if kind == KindForkComment && r.Role != domain.RoleFork {
			return userErr("fork.comment needs a fork repo")
		}
		if kind != KindForkComment && r.Role != domain.RoleUpstream {
			return userErr("%s is not an upstream repo (use fork.comment for forks)", r.FullName)
		}
		if p.Number == 0 || strings.TrimSpace(p.Body) == "" {
			return userErr("number and body are required")
		}
	case KindReplyReview:
		if _, err := upstreamRepo(); err != nil {
			return err
		}
		if p.Number == 0 || p.CommentID == 0 || strings.TrimSpace(p.Body) == "" {
			return userErr("number, comment_id and body are required")
		}
	case KindUpdate:
		if _, err := upstreamRepo(); err != nil {
			return err
		}
		if p.Number == 0 || (p.Title == "" && p.Body == "") {
			return userErr("number and title or body are required")
		}
	case KindClose:
		if _, err := upstreamRepo(); err != nil {
			return err
		}
		if p.Number == 0 {
			return userErr("number is required")
		}
		switch p.StateReason {
		case "", "completed", "not_planned":
		default:
			return userErr("state_reason must be completed or not_planned")
		}
	case KindInclude, KindExclude:
		if p.ChangeID == "" && item != nil {
			p.ChangeID = item.ID
		}
		if p.ChangeID == "" {
			return userErr("change_id is required")
		}
		if p.TargetID == "" {
			ts, _ := s.Store.Targets().List(ctx, ws)
			if len(ts) == 1 {
				p.TargetID = ts[0].ID
			}
		}
		t, err := s.Store.Targets().Get(ctx, p.TargetID)
		if err != nil || t.WorkspaceID != ws {
			return userErr("target_id is required (no unique integration target)")
		}
	case KindPromote:
		if p.TargetID == "" || p.BuildID == "" || p.SHA == "" {
			return userErr("target_id, build_id and sha are required")
		}
	case KindDrop:
		if item == nil {
			return userErr("item is required")
		}
	}
	return nil
}

// amberPolicy applies the workspace's amber auto-approval policy.
func (s *Service) amberPolicy(ctx context.Context, ws string, item *domain.Item, kind string) (bool, string) {
	w, err := s.Store.Workspaces().Get(ctx, ws)
	if err != nil || !w.Settings.Policies.AmberAutoApprove {
		return false, ""
	}
	if kind != KindInclude && kind != KindExclude {
		return false, ""
	}
	if kind == KindExclude {
		return true, "exclusion is always safe to revert"
	}
	pol := w.Settings.Policies
	if item == nil {
		return false, ""
	}
	if pol.RequireForkApproval && !item.Conditions.True(domain.CondForkApproved) {
		return false, ""
	}
	if pol.RequireGreenCI {
		ls, _ := s.Store.Landings().ListByItem(ctx, item.ID)
		for _, l := range ls {
			if l.Side == domain.SideFork && l.Kind == domain.LandingPR && l.CIState == "failure" {
				return false, ""
			}
		}
	}
	return true, "fork approved and CI green"
}

func (s *Service) autoApprove(ctx context.Context, a *domain.Action, why string) error {
	ap := &domain.Approval{WorkspaceID: a.WorkspaceID, UserID: "system", Device: why, Decision: "approve", ActionIDs: []string{a.ID}, Hashes: []string{a.ContentHash}, DecidedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(24 * time.Hour)}
	if err := s.Store.Approvals().Create(ctx, ap); err != nil {
		return err
	}
	a.Status, a.ApprovalID = domain.ActionApproved, ap.ID
	if err := s.Store.Actions().Update(ctx, a); err != nil {
		return err
	}
	s.audit(ctx, a.WorkspaceID, a.ItemID, "action.approved", map[string]any{"action": a.ID, "by": why})
	s.Kick()
	return nil
}

// Decide approves or rejects a batch of actions for a user.
func (s *Service) Decide(ctx context.Context, ws, userID, device string, ids []string, decision, note string) (*domain.Approval, error) {
	if decision != "approve" && decision != "reject" {
		return nil, userErr("decision must be approve or reject")
	}
	if len(ids) == 0 {
		return nil, userErr("no actions selected")
	}
	w, err := s.Store.Workspaces().Get(ctx, ws)
	if err != nil {
		return nil, err
	}
	ttl := time.Duration(w.Settings.Policies.ApprovalTTLHours) * time.Hour
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	now := time.Now().UTC()
	ap := &domain.Approval{WorkspaceID: ws, UserID: userID, Device: device, Decision: decision, DecidedAt: now, ExpiresAt: now.Add(ttl)}
	var acts []domain.Action
	for _, id := range ids {
		a, err := s.Store.Actions().Get(ctx, id)
		if err != nil || a.WorkspaceID != ws {
			return nil, userErr("action %s not found", id)
		}
		if a.Status != domain.ActionPending {
			return nil, userErr("action %s is %s, not pending", id, a.Status)
		}
		acts = append(acts, *a)
		ap.ActionIDs = append(ap.ActionIDs, a.ID)
		ap.Hashes = append(ap.Hashes, a.ContentHash)
	}
	err = s.Store.Tx(ctx, func(tx store.Store) error {
		if err := tx.Approvals().Create(ctx, ap); err != nil {
			return err
		}
		for i := range acts {
			a := &acts[i]
			a.ApprovalID = ap.ID
			if decision == "approve" {
				a.Status = domain.ActionApproved
			} else {
				a.Status = domain.ActionRejected
				a.Note = note
			}
			if err := tx.Actions().Update(ctx, a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, a := range acts {
		s.audit(ctx, ws, a.ItemID, "action."+map[string]string{"approve": "approved", "reject": "rejected"}[decision], map[string]any{"action": a.ID, "hash": a.ContentHash, "by": userID, "device": device, "note": note})
		if decision == "reject" && a.ItemID != "" {
			// the note becomes feedback for the agent
			body := "Action " + a.Kind + " was rejected."
			if note != "" {
				body += " Note from the developer: " + note
			}
			f := &domain.Feedback{WorkspaceID: ws, ItemID: a.ItemID, SourceKind: "rejection", SourceID: a.ID, Author: "developer", Body: body}
			if _, err := s.Store.Feedback().Upsert(ctx, f); err == nil {
				s.Notify(ctx, ws, a.ItemID, "action rejected", []string{a.ID, f.ID}, false)
			}
		}
		if a.ItemID != "" {
			_ = s.Tracker.Recompute(ctx, a.ItemID)
		}
		s.Bus.Publish(bus.Event{Topic: "action", WorkspaceID: ws, ID: a.ID})
	}
	s.Bus.Publish(bus.Event{Topic: "approval", WorkspaceID: ws, ID: ap.ID})
	if decision == "approve" {
		s.Kick()
	}
	return ap, nil
}

// Cancel withdraws a pending action.
func (s *Service) Cancel(ctx context.Context, ws, id, by string) error {
	a, err := s.Store.Actions().Get(ctx, id)
	if err != nil || a.WorkspaceID != ws {
		return store.ErrNotFound
	}
	if err := s.Store.Actions().Transition(ctx, id, domain.ActionPending, domain.ActionCancelled); err != nil {
		return userErr("only pending actions can be cancelled")
	}
	s.audit(ctx, ws, a.ItemID, "action.cancelled", map[string]any{"action": id, "by": by})
	if a.ItemID != "" {
		_ = s.Tracker.Recompute(ctx, a.ItemID)
	}
	s.Bus.Publish(bus.Event{Topic: "action", WorkspaceID: ws, ID: id})
	return nil
}

// Kick wakes the executor loop.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Run executes approved actions as they appear.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		s.executeApproved(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

func (s *Service) executeApproved(ctx context.Context) {
	wss, err := s.Store.Workspaces().List(ctx)
	if err != nil {
		return
	}
	for _, w := range wss {
		acts, err := s.Store.Actions().List(ctx, store.ActionFilter{WorkspaceID: w.ID, Status: []domain.ActionStatus{domain.ActionApproved}, Limit: 50})
		if err != nil {
			continue
		}
		// oldest first
		for i := len(acts) - 1; i >= 0; i-- {
			if err := s.Execute(ctx, acts[i].ID); err != nil {
				s.Log.Warn("execute action", "action", acts[i].ID, "err", err)
			}
		}
	}
}

// ErrStale means the approved content no longer matches.
var ErrStale = errors.New("approval does not match the current content")

// Execute runs one approved action after re-checking its approval.
func (s *Service) Execute(ctx context.Context, id string) error {
	a, err := s.Store.Actions().Get(ctx, id)
	if err != nil {
		return err
	}
	if a.Status != domain.ActionApproved {
		return nil
	}
	fail := func(err error) error {
		a.Status, a.Error = domain.ActionFailed, err.Error()
		_ = s.Store.Actions().Update(ctx, a)
		s.audit(ctx, a.WorkspaceID, a.ItemID, "action.failed", map[string]any{"action": a.ID, "error": err.Error()})
		s.Notify(ctx, a.WorkspaceID, a.ItemID, "action failed", []string{a.ID}, false)
		s.Bus.Publish(bus.Event{Topic: "action", WorkspaceID: a.WorkspaceID, ID: a.ID})
		if a.ItemID != "" {
			_ = s.Tracker.Recompute(ctx, a.ItemID)
		}
		return err
	}
	ap, err := s.Store.Approvals().Get(ctx, a.ApprovalID)
	if err != nil || ap.Decision != "approve" {
		return fail(fmt.Errorf("%w: no approval", ErrStale))
	}
	// recompute the hash from the stored payload and check the approval covers it
	if Hash(a.Kind, a.Payload) != a.ContentHash {
		return fail(fmt.Errorf("%w: payload changed after approval", ErrStale))
	}
	covered := false
	for i, aid := range ap.ActionIDs {
		if aid == a.ID && i < len(ap.Hashes) && ap.Hashes[i] == a.ContentHash {
			covered = true
		}
	}
	if !covered {
		return fail(fmt.Errorf("%w: approval does not cover this content", ErrStale))
	}
	if s.expired(ctx, ap) {
		return fail(errors.New("approval expired; request the action again"))
	}
	var p Payload
	if err := json.Unmarshal(a.Payload, &p); err != nil {
		return fail(err)
	}
	if err := s.Store.Actions().Transition(ctx, a.ID, domain.ActionApproved, domain.ActionExecuting); err != nil {
		return nil // someone else is executing it
	}
	a.Status = domain.ActionExecuting
	s.mu.Lock()
	ex := s.executors[a.Kind]
	s.mu.Unlock()
	if ex == nil {
		return fail(fmt.Errorf("no executor for %s", a.Kind))
	}
	url, err := ex(ctx, s, a, p)
	if err != nil {
		return fail(err)
	}
	a.Status, a.ResultURL, a.Error = domain.ActionExecuted, url, ""
	if err := s.Store.Actions().Update(ctx, a); err != nil {
		return err
	}
	s.audit(ctx, a.WorkspaceID, a.ItemID, "action.executed", map[string]any{"action": a.ID, "kind": a.Kind, "result": url, "hash": a.ContentHash})
	if a.Tier != domain.TierGreen && a.Kind != KindAwayReply {
		s.Notify(ctx, a.WorkspaceID, a.ItemID, "action executed", []string{a.ID}, false)
	}
	if a.ItemID != "" {
		_ = s.Tracker.Recompute(ctx, a.ItemID)
	}
	s.Bus.Publish(bus.Event{Topic: "action", WorkspaceID: a.WorkspaceID, ID: a.ID})
	return nil
}

// expired applies the approval TTL, not counting time spent in pauses
// (design 11.3: approvals don't go stale while the developer is away).
func (s *Service) expired(ctx context.Context, ap *domain.Approval) bool {
	now := time.Now()
	if ap.UserID == "system" {
		return false
	}
	exp := ap.ExpiresAt
	pauses, _ := s.Store.Pauses().List(ctx, ap.WorkspaceID)
	for _, p := range pauses {
		start, end := p.Start, p.End
		if end.Before(ap.DecidedAt) || start.After(now) {
			continue
		}
		if start.Before(ap.DecidedAt) {
			start = ap.DecidedAt
		}
		if end.After(now) {
			end = now
		}
		if end.After(start) {
			exp = exp.Add(end.Sub(start))
		}
	}
	return now.After(exp)
}

func (s *Service) audit(ctx context.Context, ws, itemID, typ string, payload any) {
	b, _ := json.Marshal(payload)
	if _, err := s.Store.Events().Append(ctx, &domain.Event{WorkspaceID: ws, Source: "actions", Type: typ, ItemID: itemID, Payload: b}); err != nil {
		s.Log.Warn("audit", "err", err)
	}
}

func (s *Service) client(ctx context.Context, ws string) (*github.Client, error) {
	gh, _, err := s.Creds.Client(ctx, ws)
	return gh, err
}

// Preview renders a payload for the dashboard.
func Preview(a domain.Action) any {
	var p Payload
	_ = json.Unmarshal(a.Payload, &p)
	return p
}

// RenderAway fills the away template ({until} is the pause end date).
func RenderAway(tmpl string, p *domain.Pause, loc *time.Location) string {
	if loc == nil {
		loc = time.UTC
	}
	return strings.ReplaceAll(tmpl, "{until}", p.End.In(loc).Format("Mon 2 Jan"))
}

// RequestAway queues an away reply on an upstream PR or issue. It is
// approved by the developer's template approval when the pause's template
// still hashes to what they approved, and is otherwise left pending.
func (s *Service) RequestAway(ctx context.Context, ws, itemID, repo string, number int, p *domain.Pause, loc *time.Location) (*domain.Action, error) {
	if !p.AwayNotice || p.AwayApprovedBy == "" || TextHash(p.AwayTemplate) != p.AwayTemplateHash {
		return nil, userErr("away notice is not approved for this pause")
	}
	body := RenderAway(p.AwayTemplate, p, loc)
	pl := Payload{Repo: repo, Number: number, Body: body}
	canon, err := Canonical(pl)
	if err != nil {
		return nil, err
	}
	a := &domain.Action{WorkspaceID: ws, ItemID: itemID, Kind: KindAwayReply, Tier: domain.TierRed, Payload: canon, ContentHash: Hash(KindAwayReply, canon), Status: domain.ActionPending, RequestedBy: "system:away"}
	if err := s.Store.Actions().Create(ctx, a); err != nil {
		return nil, err
	}
	ap := &domain.Approval{WorkspaceID: ws, UserID: p.AwayApprovedBy, Device: "away template " + p.AwayTemplateHash[:12], Decision: "approve", ActionIDs: []string{a.ID}, Hashes: []string{a.ContentHash}, DecidedAt: time.Now().UTC(), ExpiresAt: p.End}
	if err := s.Store.Approvals().Create(ctx, ap); err != nil {
		return nil, err
	}
	a.Status, a.ApprovalID = domain.ActionApproved, ap.ID
	if err := s.Store.Actions().Update(ctx, a); err != nil {
		return nil, err
	}
	s.audit(ctx, ws, itemID, "action.requested", map[string]any{"action": a.ID, "kind": KindAwayReply, "pause": p.ID, "template": p.AwayTemplateHash})
	s.Kick()
	return a, nil
}

// ApproveSystem approves a pending action on behalf of a policy.
func (s *Service) ApproveSystem(ctx context.Context, a *domain.Action, why string) error {
	if err := s.Store.Actions().Transition(ctx, a.ID, domain.ActionPending, domain.ActionPending); err != nil {
		return err
	}
	return s.autoApprove(ctx, a, why)
}
