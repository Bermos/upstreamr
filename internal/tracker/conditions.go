package tracker

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// RecomputeAll recomputes conditions for every non-archived item.
func (t *Tracker) RecomputeAll(ctx context.Context, ws string) error {
	items, err := t.Store.Items().List(ctx, store.ItemFilter{WorkspaceID: ws})
	if err != nil {
		return err
	}
	integ, err := t.ComputeIntegration(ctx, ws, items)
	if err != nil {
		t.Log.Warn("integration state", "err", err)
		integ = &IntegrationState{Integrated: map[string]Containment{}, Deployed: map[string]Containment{}, Targets: map[string]string{}}
	}
	t.mu.Lock()
	t.lastInteg = integ
	t.mu.Unlock()
	for i := range items {
		changed, err := t.recompute(ctx, &items[i], integ)
		if err != nil {
			return err
		}
		if changed {
			t.Bus.Publish(bus.Event{Topic: "item", WorkspaceID: ws, ID: items[i].ID})
		}
	}
	return nil
}

// Recompute recomputes one item using the last integration state.
func (t *Tracker) Recompute(ctx context.Context, itemID string) error {
	it, err := t.Store.Items().Get(ctx, itemID)
	if err != nil {
		return err
	}
	t.mu.Lock()
	integ := t.lastInteg
	t.mu.Unlock()
	if integ == nil {
		integ = &IntegrationState{Integrated: map[string]Containment{}, Deployed: map[string]Containment{}, Targets: map[string]string{}}
	}
	changed, err := t.recompute(ctx, it, integ)
	if changed {
		t.Bus.Publish(bus.Event{Topic: "item", WorkspaceID: it.WorkspaceID, ID: it.ID})
	}
	return err
}

// LastIntegration returns the most recent integration state.
func (t *Tracker) LastIntegration() *IntegrationState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastInteg
}

func (t *Tracker) recompute(ctx context.Context, it *domain.Item, integ *IntegrationState) (bool, error) {
	st := t.Store
	now := time.Now().UTC()
	ls, err := st.Landings().ListByItem(ctx, it.ID)
	if err != nil {
		return false, err
	}
	fbs, err := st.Feedback().ListByItem(ctx, it.ID, true)
	if err != nil {
		return false, err
	}
	pending, err := st.Actions().List(ctx, store.ActionFilter{WorkspaceID: it.WorkspaceID, ItemID: it.ID, Status: []domain.ActionStatus{domain.ActionPending}})
	if err != nil {
		return false, err
	}
	before, _ := json.Marshal(it.Conditions)
	oldStage := it.Stage
	c := it.Conditions
	if c == nil {
		c = domain.Conditions{}
	}

	var forkPRs, upPRs, forkIssues, upIssues []domain.Landing
	for _, l := range ls {
		switch {
		case l.Kind == domain.LandingPR && l.Side == domain.SideFork:
			forkPRs = append(forkPRs, l)
		case l.Kind == domain.LandingPR:
			upPRs = append(upPRs, l)
		case l.Side == domain.SideFork:
			forkIssues = append(forkIssues, l)
		default:
			upIssues = append(upIssues, l)
		}
	}

	humanFB, agentFB := 0, 0
	for _, f := range fbs {
		if f.State == domain.FeedbackHuman {
			humanFB++
		} else {
			agentFB++
		}
	}
	redAmber := 0
	for _, a := range pending {
		if a.Tier != domain.TierGreen {
			redAmber++
		}
	}
	needsYouMsg := ""
	if redAmber > 0 {
		needsYouMsg = fmt.Sprintf("%d action(s) to approve", redAmber)
	}
	if humanFB > 0 {
		if needsYouMsg != "" {
			needsYouMsg += ", "
		}
		needsYouMsg += fmt.Sprintf("%d question(s) for you", humanFB)
	}

	if it.Kind == domain.KindChange {
		// ForkApproved
		approved := len(forkPRs) > 0
		for _, l := range forkPRs {
			if !(l.ReviewState == "approved" || l.State.IsMerged()) {
				approved = false
			}
		}
		c.Set(domain.CondForkApproved, approved, "", "", now)

		// Integrated / Deployed
		ic, hasI := integ.Integrated[it.ID]
		integrated := hasI && ic.Total > 0 && ic.Found == ic.Total
		msg := ""
		if hasI && ic.Total > 0 {
			msg = fmt.Sprintf("%d of %d commits in %s", ic.Found, ic.Total, ic.Ref)
			if ic.ByFiles {
				msg += " (by file content)"
			}
		}
		c.Set(domain.CondIntegrated, integrated, "", msg, now)
		dc, hasD := integ.Deployed[it.ID]
		deployed := hasD && dc.Total > 0 && dc.Found == dc.Total
		dmsg := ""
		if hasD {
			dmsg = fmt.Sprintf("%d of %d commits in %s", dc.Found, dc.Total, dc.Ref)
		}
		c.Set(domain.CondDeployed, deployed, "", dmsg, now)

		// Upstream
		upOpen, upMerged, upClosed := 0, 0, 0
		ciFail := false
		for _, l := range upPRs {
			switch {
			case l.State.IsOpen():
				upOpen++
				if l.CIState == "failure" {
					ciFail = true
				}
			case l.State.IsMerged():
				upMerged++
			default:
				upClosed++
			}
		}
		parts := len(upPRs)
		c.Set(domain.CondUpstreamOpen, upOpen > 0, "", plural(upOpen, "upstream PR"), now)
		// a closed part that was superseded by a merged one does not block
		c.Set(domain.CondUpstreamMerged, parts > 0 && upOpen == 0 && upMerged > 0, "", plural(upMerged, "merged upstream PR"), now)
		c.Set(domain.CondUpstreamClosed, parts > 0 && upOpen == 0 && upMerged == 0, "", "", now)
		c.Set(domain.CondCIFailing, ciFail, "", "", now)

		// Drifted
		forkMerged := false
		for _, l := range forkPRs {
			if l.State.IsMerged() {
				forkMerged = true
			}
		}
		hasTarget := len(integ.Integrated) > 0 || hasI
		switch {
		case hasI && ic.Outdated:
			c.Set(domain.CondDrifted, true, "IntegratedOutdated", "integration carries an older revision of this change", now)
		case hasTarget && (approved || forkMerged) && !integrated && !c.True(domain.CondUpstreamMerged):
			c.Set(domain.CondDrifted, true, "ApprovedNotIntegrated", "approved on the fork but not in integration", now)
		default:
			c.Set(domain.CondDrifted, false, "", "", now)
		}

		// Dropped: upstream has it and it's no longer carried, or abandoned
		allForkClosed := len(forkPRs) > 0
		for _, l := range forkPRs {
			if l.State != domain.StateClosed {
				allForkClosed = false
			}
		}
		dropped := it.Archived || (c.True(domain.CondUpstreamMerged) && !integrated) || (allForkClosed && len(upPRs) == 0)
		reason := ""
		if it.Archived {
			reason = "Archived"
		} else if c.True(domain.CondUpstreamMerged) {
			reason = "UpstreamHasIt"
		} else if dropped {
			reason = "Abandoned"
		}
		c.Set(domain.CondDropped, dropped, reason, "", now)

		needsAgent := agentFB > 0 || ciFail || c.True(domain.CondConflicted)
		c.Set(domain.CondNeedsAgent, needsAgent, "", plural(agentFB, "open feedback item"), now)
		c.Set(domain.CondNeedsYou, needsYouMsg != "" || c.True(domain.CondDrifted) || c.True("LinkSuggested"), "", needsYouMsg, now)

		// stage
		stage := domain.StageReview
		switch {
		case dropped:
			stage = domain.StageDropped
		case c.True(domain.CondUpstreamMerged):
			stage = domain.StageMerged
		case c.True(domain.CondUpstreamOpen):
			stage = domain.StageUpstream
		case deployed:
			stage = domain.StageDeployed
		case integrated:
			stage = domain.StageIntegrated
		}
		it.Stage = stage
	} else {
		upOpen, upClosed := 0, 0
		reason := ""
		for _, l := range upIssues {
			if l.State == domain.StateOpen {
				upOpen++
			} else {
				upClosed++
				reason = l.StateReason
			}
		}
		c.Set(domain.CondUpstreamOpen, upOpen > 0, "", "", now)
		c.Set(domain.CondUpstreamClosed, upOpen == 0 && upClosed > 0, reason, "", now)
		c.Set(domain.CondAwaitingReply, agentFB+humanFB > 0, "", plural(agentFB+humanFB, "unanswered comment"), now)
		links, _ := st.Items().Links(ctx, it.ID)
		fixers, fixedUpstream := 0, false
		for _, lk := range links {
			if lk.Kind == domain.LinkFixes && lk.ToItem == it.ID {
				fixers++
				if ch, err := st.Items().Get(ctx, lk.FromItem); err == nil && ch.Conditions.True(domain.CondUpstreamMerged) {
					fixedUpstream = true
				}
			}
		}
		lmsg := plural(fixers, "linked change")
		if fixedUpstream && upOpen > 0 {
			lmsg += "; fixed upstream, close?"
		}
		c.Set(domain.CondLinked, fixers > 0, "", lmsg, now)
		c.Set(domain.CondNeedsAgent, agentFB > 0, "", "", now)
		c.Set(domain.CondNeedsYou, needsYouMsg != "" || (fixedUpstream && upOpen > 0), "", needsYouMsg, now)
		allForkClosed := len(forkIssues) > 0
		for _, l := range forkIssues {
			if l.State == domain.StateOpen {
				allForkClosed = false
			}
		}
		c.Set(domain.CondDropped, it.Archived, "", "", now)
		stage := domain.StageIssueFork
		switch {
		case it.Archived:
			stage = domain.StageDropped
		case c.True(domain.CondUpstreamClosed):
			stage = domain.StageIssueClosed
		case upOpen > 0 && !c.True(domain.CondAwaitingReply) && hasComments(fbs, upIssues):
			stage = domain.StageIssueAnswer
		case upOpen > 0:
			stage = domain.StageIssueOpen
		case allForkClosed:
			stage = domain.StageIssueClosed
		}
		it.Stage = stage
	}
	it.Conditions = c
	after, _ := json.Marshal(c)
	if it.Stage != oldStage {
		it.StageSince = now
		t.appendEvent(ctx, it.WorkspaceID, it.ID, "stage", map[string]string{"from": string(oldStage), "to": string(it.Stage)})
	}
	if string(before) == string(after) && it.Stage == oldStage {
		return false, nil
	}
	return true, st.Items().Update(ctx, it)
}

func hasComments(open []domain.Feedback, upIssues []domain.Landing) bool {
	// "answered" = upstream issue has had maintainer feedback that is now addressed
	return len(open) == 0 && len(upIssues) > 0 && upIssues[0].ForgeUpdated.After(upIssues[0].ForgeCreated.Add(time.Minute))
}

func plural(n int, what string) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "1 " + what
	default:
		return fmt.Sprintf("%d %ss", n, what)
	}
}
