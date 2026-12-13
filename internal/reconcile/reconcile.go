// Package reconcile implements L3 (design section 9): the integration branch
// is derived from (base, desired set). Each build merges or replays the
// desired changes onto the base in order, skips changes already merged
// upstream, marks conflicts and wakes the owning agent, and pushes the
// candidate to <branch>-next. Promotion moves the branch to a candidate after
// approval and tags the previous tip so rollback is one ref move.
package reconcile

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

	"github.com/Bermos/upstreamr/internal/actions"
	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/creds"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/forge/github"
	"github.com/Bermos/upstreamr/internal/gitcache"
	"github.com/Bermos/upstreamr/internal/store"
	"github.com/Bermos/upstreamr/internal/tracker"
)

// Build statuses.
const (
	StatusCandidate  = "candidate"
	StatusPromoted   = "promoted"
	StatusFailed     = "failed"
	StatusSuperseded = "superseded"
)

// Signaler wakes agents (the inbox).
type Signaler interface {
	Signal(ctx context.Context, ws, itemID, reason string, details []string, urgent bool)
}

// Reconciler builds and promotes integration candidates.
type Reconciler struct {
	Store   store.Store
	Tracker *tracker.Tracker
	Actions *actions.Service
	Creds   *creds.Provider
	Bus     *bus.Bus
	Signals Signaler
	Log     *slog.Logger
	// Push disables pushing to the fork when false (tests, dry runs).
	Push bool

	mu   sync.Mutex
	kick chan struct{}
}

// New creates a reconciler and registers the promote executor.
func New(s store.Store, tr *tracker.Tracker, act *actions.Service, cp *creds.Provider, b *bus.Bus, sig Signaler, log *slog.Logger) *Reconciler {
	r := &Reconciler{Store: s, Tracker: tr, Actions: act, Creds: cp, Bus: b, Signals: sig, Log: log, Push: true, kick: make(chan struct{}, 1)}
	if act != nil {
		act.Register(actions.KindPromote, r.execPromote)
	}
	return r
}

// Kick asks for a reconcile pass soon.
func (r *Reconciler) Kick() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Run reconciles every L3 target periodically and when kicked.
func (r *Reconciler) Run(ctx context.Context) {
	events, cancel := r.Bus.Subscribe()
	defer cancel()
	t := time.NewTicker(3 * time.Minute)
	defer t.Stop()
	for {
		r.reconcileAll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-r.kick:
		case e, ok := <-events:
			if !ok {
				return
			}
			// desired set changes and syncs can change the inputs
			if e.Topic != "sync" && e.Topic != "action" {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func (r *Reconciler) reconcileAll(ctx context.Context) {
	wss, err := r.Store.Workspaces().List(ctx)
	if err != nil {
		return
	}
	for _, w := range wss {
		ts, err := r.Store.Targets().List(ctx, w.ID)
		if err != nil {
			continue
		}
		for _, t := range ts {
			if !t.Reconcile {
				continue
			}
			if _, err := r.Build(ctx, t.ID, false); err != nil {
				r.Log.Warn("integration build", "target", t.ID, "err", err)
			}
			r.gate(ctx, &t)
		}
	}
}

// input is what a build depends on; equal inputs give equal builds.
type input struct {
	Base    string
	Mode    domain.BuildMode
	Entries []domain.BuildEntry
}

func (in input) key() string {
	b, _ := json.Marshal(in)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Plan resolves the desired set to commits, skipping what upstream merged.
func (r *Reconciler) plan(ctx context.Context, g *gitcache.Repo, t *domain.IntegrationTarget, baseSHA string) (input, []domain.BuildEntry) {
	in := input{Base: baseSHA, Mode: t.BuildMode}
	var skipped []domain.BuildEntry
	for _, id := range t.DesiredSet {
		it, err := r.Store.Items().Get(ctx, id)
		if err != nil {
			skipped = append(skipped, domain.BuildEntry{ChangeID: id, Reason: "item not found"})
			continue
		}
		if it.Archived {
			skipped = append(skipped, domain.BuildEntry{ChangeID: id, Reason: "dropped"})
			continue
		}
		head := ""
		if it.CurrentRevisionID != "" {
			if rev, err := r.Store.Revisions().Get(ctx, it.CurrentRevisionID); err == nil {
				head = rev.HeadSHA
			}
		}
		if head == "" {
			skipped = append(skipped, domain.BuildEntry{ChangeID: id, Reason: "no fork revision yet"})
			continue
		}
		if !g.HasCommit(ctx, head) {
			skipped = append(skipped, domain.BuildEntry{ChangeID: id, HeadSHA: head, Reason: "head not fetched yet"})
			continue
		}
		if it.Conditions.True(domain.CondUpstreamMerged) || g.IsAncestor(ctx, head, baseSHA) {
			skipped = append(skipped, domain.BuildEntry{ChangeID: id, HeadSHA: head, Reason: "merged upstream"})
			continue
		}
		in.Entries = append(in.Entries, domain.BuildEntry{ChangeID: id, HeadSHA: head})
	}
	return in, skipped
}

// ErrNotL3 means the target is not reconciled.
var ErrNotL3 = errors.New("target does not rebuild from its desired set")

// Build derives a candidate for a target. Without force it returns the
// latest build when nothing changed.
func (r *Reconciler) Build(ctx context.Context, targetID string, force bool) (*domain.Build, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, err := r.Store.Targets().Get(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if !t.Reconcile {
		return nil, ErrNotL3
	}
	g, fork, _, baseRef, err := r.Tracker.TargetGit(ctx, t)
	if err != nil {
		return nil, err
	}
	baseSHA := g.RevParse(ctx, baseRef)
	if baseSHA == "" {
		return nil, fmt.Errorf("base %s not fetched yet", t.BaseRef)
	}
	in, skipped := r.plan(ctx, g, t, baseSHA)
	key := in.key()
	if prev, err := r.Store.Builds().ListByTarget(ctx, t.ID, 1); err == nil && len(prev) > 0 && !force {
		if strings.Contains(prev[0].Log, "inputs "+key) {
			return &prev[0], nil
		}
	}
	seq, err := r.Store.Builds().NextSeq(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	b := &domain.Build{WorkspaceID: t.WorkspaceID, TargetID: t.ID, Seq: seq, BaseSHA: baseSHA, Skipped: skipped, Status: StatusCandidate}
	var log []string
	log = append(log, "inputs "+key, fmt.Sprintf("base %s = %s", t.BaseRef, baseSHA))
	acc := baseSHA
	var conflicted []domain.BuildEntry
	for _, e := range in.Entries {
		it, _ := r.Store.Items().Get(ctx, e.ChangeID)
		title := e.ChangeID
		if it != nil {
			title = it.Title
		}
		next, files, err := r.apply(ctx, g, t.BuildMode, acc, baseSHA, e.HeadSHA, title, e.ChangeID)
		if errors.Is(err, gitcache.ErrConflict) {
			e.Reason = "conflict: " + strings.Join(files, ", ")
			b.Skipped = append(b.Skipped, e)
			conflicted = append(conflicted, e)
			log = append(log, fmt.Sprintf("skip %s (%s): conflict in %s", e.ChangeID, short(e.HeadSHA), strings.Join(files, ", ")))
			continue
		}
		if err != nil {
			b.Status = StatusFailed
			log = append(log, fmt.Sprintf("error applying %s: %v", e.ChangeID, err))
			break
		}
		acc = next
		b.Included = append(b.Included, e)
		log = append(log, fmt.Sprintf("apply %s (%s) -> %s", e.ChangeID, short(e.HeadSHA), short(acc)))
	}
	if b.Status != StatusFailed {
		b.ResultSHA = acc
		ref := fmt.Sprintf("refs/upstreamr/builds/%s/%d", t.ID, seq)
		if err := g.UpdateRef(ctx, ref, acc); err != nil {
			return nil, err
		}
		if r.Push {
			if err := g.Push(ctx, fork.CloneURL, "+"+acc+":refs/heads/"+t.Branch+"-next"); err != nil {
				log = append(log, "push "+t.Branch+"-next failed: "+err.Error())
			} else {
				log = append(log, "pushed "+t.Branch+"-next")
			}
		}
	}
	b.Log = strings.Join(log, "\n")
	if err := r.Store.Builds().Create(ctx, b); err != nil {
		return nil, err
	}
	// older candidates are superseded
	if olds, err := r.Store.Builds().ListByTarget(ctx, t.ID, 20); err == nil {
		for _, o := range olds {
			if o.ID != b.ID && o.Status == StatusCandidate {
				o.Status = StatusSuperseded
				_ = r.Store.Builds().Update(ctx, &o)
			}
		}
	}
	r.markConflicts(ctx, t, b, conflicted)
	r.audit(ctx, t.WorkspaceID, "", "integration.build", map[string]any{"target": t.ID, "build": b.ID, "seq": seq, "result": b.ResultSHA, "included": len(b.Included), "skipped": len(b.Skipped), "status": b.Status})
	r.Bus.Publish(bus.Event{Topic: "build", WorkspaceID: t.WorkspaceID, ID: b.ID})
	return b, nil
}

func (r *Reconciler) apply(ctx context.Context, g *gitcache.Repo, mode domain.BuildMode, acc, base, head, title, changeID string) (string, []string, error) {
	if mode == domain.BuildReplay {
		mb, err := g.MergeBase(ctx, head, base)
		if err != nil {
			return "", nil, err
		}
		commits, err := g.RevList(ctx, head, mb)
		if err != nil {
			return "", nil, err
		}
		cur := acc
		for _, c := range commits {
			next, files, err := g.CherryPick(ctx, cur, c)
			if err != nil {
				return "", files, err
			}
			cur = next
		}
		return cur, nil, nil
	}
	tree, files, err := g.MergeTree(ctx, acc, head)
	if err != nil {
		return "", files, err
	}
	msg := fmt.Sprintf("Merge %s\n\nupstreamr integration build: change %s at %s", title, changeID, head)
	c, err := g.CommitTree(ctx, tree, msg, acc, head)
	return c, nil, err
}

// markConflicts sets Conflicted on skipped changes, clears it on included
// ones, and wakes the owners of new conflicts.
func (r *Reconciler) markConflicts(ctx context.Context, t *domain.IntegrationTarget, b *domain.Build, conflicted []domain.BuildEntry) {
	now := time.Now().UTC()
	isConf := map[string]domain.BuildEntry{}
	for _, e := range conflicted {
		isConf[e.ChangeID] = e
	}
	for _, id := range t.DesiredSet {
		e, conf := isConf[id]
		var newly bool
		_, err := r.Tracker.UpdateItem(ctx, t.WorkspaceID, id, func(it *domain.Item) error {
			was := it.Conditions.True(domain.CondConflicted)
			if conf {
				newly = !was
				it.Conditions.Set(domain.CondConflicted, true, "BuildConflict", fmt.Sprintf("build %d on %s: %s", b.Seq, t.Branch, e.Reason), now)
			} else if was {
				it.Conditions.Set(domain.CondConflicted, false, "Applied", fmt.Sprintf("applies cleanly in build %d", b.Seq), now)
			}
			return nil
		})
		if err != nil {
			continue
		}
		if newly && r.Signals != nil {
			r.Signals.Signal(ctx, t.WorkspaceID, id, "conflict in integration build", []string{"build " + b.ID, e.Reason, "rebase onto " + t.BaseRef + " and the changes before it in the desired set"}, true)
		}
		_ = r.Tracker.Recompute(ctx, id)
	}
}

// gate requests promotion of the newest candidate once fork CI on it is
// green. Promotion is amber: auto-approved when the workspace policy allows.
func (r *Reconciler) gate(ctx context.Context, t *domain.IntegrationTarget) {
	bs, err := r.Store.Builds().ListByTarget(ctx, t.ID, 1)
	if err != nil || len(bs) == 0 || bs[0].Status != StatusCandidate || bs[0].ResultSHA == "" || bs[0].ResultSHA == t.HeadSHA {
		return
	}
	b := bs[0]
	if r.Actions == nil || r.Creds == nil {
		return
	}
	// a promotion the developer rejected or that failed is not asked again
	done, _ := r.Store.Actions().List(ctx, store.ActionFilter{WorkspaceID: t.WorkspaceID, Status: []domain.ActionStatus{domain.ActionRejected, domain.ActionFailed, domain.ActionCancelled}, Limit: 200})
	for _, x := range done {
		if x.Kind == actions.KindPromote && strings.Contains(string(x.Payload), b.ID) {
			return
		}
	}
	gh, _, err := r.Creds.Client(ctx, t.WorkspaceID)
	if err != nil {
		return
	}
	fork, err := r.Store.Repos().Get(ctx, t.RepoID)
	if err != nil {
		return
	}
	state, err := ciState(ctx, gh, fork.FullName, b.ResultSHA)
	if err != nil || state != "success" {
		return
	}
	a, err := r.Actions.Request(ctx, t.WorkspaceID, "", actions.KindPromote, actions.Payload{TargetID: t.ID, BuildID: b.ID, SHA: b.ResultSHA}, "system:reconciler")
	if err != nil {
		r.Log.Warn("request promote", "err", err)
		return
	}
	if a.Status == domain.ActionPending {
		if w, err := r.Store.Workspaces().Get(ctx, t.WorkspaceID); err == nil && w.Settings.Policies.AmberAutoApprove {
			_ = r.Actions.ApproveSystem(ctx, a, "policy: candidate CI green")
		}
	}
}

func ciState(ctx context.Context, gh *github.Client, repo, sha string) (string, error) {
	runs, err := gh.CheckRuns(ctx, repo, sha)
	if err != nil {
		return "", err
	}
	st, n, err := gh.CombinedStatus(ctx, repo, sha)
	if err != nil {
		return "", err
	}
	return github.SummarizeCI(runs, st, n), nil
}

// execPromote moves the target branch to a build's result and tags the
// previous tip. It also serves rollback to an older build.
func (r *Reconciler) execPromote(ctx context.Context, s *actions.Service, a *domain.Action, p actions.Payload) (string, error) {
	t, err := r.Store.Targets().Get(ctx, p.TargetID)
	if err != nil || t.WorkspaceID != a.WorkspaceID {
		return "", errors.New("target not found")
	}
	b, err := r.Store.Builds().Get(ctx, p.BuildID)
	if err != nil || b.TargetID != t.ID || b.ResultSHA != p.SHA {
		return "", fmt.Errorf("%w: build %s does not produce %s", actions.ErrStale, p.BuildID, short(p.SHA))
	}
	g, fork, tipRef, _, err := r.Tracker.TargetGit(ctx, t)
	if err != nil {
		return "", err
	}
	old := g.RevParse(ctx, tipRef)
	if !g.HasCommit(ctx, b.ResultSHA) {
		return "", errors.New("build result is not in the local mirror")
	}
	refspecs := []string{"+" + b.ResultSHA + ":refs/heads/" + t.Branch}
	if old != "" && old != b.ResultSHA {
		prevSeq := b.Seq - 1
		if pb, err := r.Store.Builds().FindBySHA(ctx, t.WorkspaceID, old); err == nil {
			prevSeq = pb.Seq
		}
		refspecs = append(refspecs, fmt.Sprintf("%s:refs/tags/%s/%d", old, t.Branch, prevSeq))
	}
	if r.Push {
		if err := g.Push(ctx, fork.CloneURL, refspecs...); err != nil {
			return "", err
		}
	}
	_ = g.UpdateRef(ctx, tipRef, b.ResultSHA)
	_ = r.Store.Targets().SetHead(ctx, t.ID, b.ResultSHA)
	if olds, err := r.Store.Builds().ListByTarget(ctx, t.ID, 50); err == nil {
		for _, o := range olds {
			if o.ID != b.ID && o.Status == StatusPromoted {
				o.Status = StatusSuperseded
				_ = r.Store.Builds().Update(ctx, &o)
			}
		}
	}
	b.Status, b.PromotedAt = StatusPromoted, time.Now().UTC()
	if err := r.Store.Builds().Update(ctx, b); err != nil {
		return "", err
	}
	r.Tracker.MarkDirty(fork.ID)
	r.Bus.Publish(bus.Event{Topic: "build", WorkspaceID: t.WorkspaceID, ID: b.ID})
	return fork.HTMLURL + "/tree/" + t.Branch, nil
}

func (r *Reconciler) audit(ctx context.Context, ws, itemID, typ string, payload any) {
	b, _ := json.Marshal(payload)
	_, _ = r.Store.Events().Append(ctx, &domain.Event{WorkspaceID: ws, Source: "reconcile", Type: typ, ItemID: itemID, Payload: b})
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
