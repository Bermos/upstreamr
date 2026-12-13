// Package storetest is the shared contract test suite that every store
// backend must pass.
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
)

// Run runs the contract suite. open must return a fresh, empty store.
func Run(t *testing.T, open func(t *testing.T) store.Store) {
	tests := map[string]func(*testing.T, store.Store){
		"workspaces":  testWorkspaces,
		"repos":       testRepos,
		"items":       testItems,
		"landings":    testLandings,
		"revisions":   testRevisions,
		"feedback":    testFeedback,
		"actions":     testActions,
		"agents":      testAgentsTokens,
		"work":        testWork,
		"leases":      testLeases,
		"events":      testEvents,
		"pauses":      testPauses,
		"targets":     testTargets,
		"tx_rollback": testTxRollback,
		"oauth":       testOAuth,
	}
	for name, fn := range tests {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			defer s.Close()
			fn(t, s)
		})
	}
}

func ws(t *testing.T, s store.Store) *domain.Workspace {
	t.Helper()
	w := &domain.Workspace{Name: "test-" + domain.NewID(), Settings: domain.WorkspaceSettings{Schedule: domain.DefaultSchedule()}}
	must(t, s.Workspaces().Create(context.Background(), w))
	return w
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func repo(t *testing.T, s store.Store, w *domain.Workspace, name string, id int64, role domain.RepoRole) *domain.Repo {
	t.Helper()
	r := &domain.Repo{WorkspaceID: w.ID, Forge: "github", ForgeRepoID: id, FullName: name, Role: role}
	must(t, s.Repos().Upsert(context.Background(), r))
	return r
}

func testWorkspaces(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	got, err := s.Workspaces().GetByName(ctx, w.Name)
	must(t, err)
	if got.ID != w.ID || got.Settings.Schedule.WorkIntervalMinutes != 15 {
		t.Fatalf("unexpected workspace %+v", got)
	}
	if err := s.Workspaces().Create(ctx, &domain.Workspace{Name: w.Name}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate name: want conflict, got %v", err)
	}
	u := &domain.User{Forge: "github", ForgeID: 42, Login: "octo"}
	must(t, s.Users().Upsert(ctx, u))
	u2 := &domain.User{Forge: "github", ForgeID: 42, Login: "octo-renamed"}
	must(t, s.Users().Upsert(ctx, u2))
	if u2.ID != u.ID {
		t.Fatal("upsert by forge id must keep the user id")
	}
	must(t, s.Workspaces().AddMember(ctx, &domain.Member{WorkspaceID: w.ID, UserID: u.ID, Role: "owner"}))
	ms, err := s.Workspaces().Members(ctx, w.ID)
	must(t, err)
	if len(ms) != 1 || ms[0].Login != "octo-renamed" {
		t.Fatalf("members %+v", ms)
	}
	must(t, s.Users().PutToken(ctx, &domain.ForgeToken{UserID: u.ID, Forge: "github", Ciphertext: []byte{1, 2, 3}}))
	tok, err := s.Users().GetToken(ctx, u.ID, "github")
	must(t, err)
	if len(tok.Ciphertext) != 3 {
		t.Fatal("token roundtrip")
	}
}

func testRepos(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	up := repo(t, s, w, "apache/incubator-devlake", 1, domain.RoleUpstream)
	fork := repo(t, s, w, "me/devlake", 2, domain.RoleFork)
	fork.UpstreamRepoID = up.ID
	must(t, s.Repos().Upsert(ctx, fork))
	// rename upstream
	up.FullName = "apache/devlake"
	must(t, s.Repos().Upsert(ctx, up))
	got, err := s.Repos().GetByName(ctx, w.ID, "apache/incubator-devlake")
	must(t, err)
	if got.ID != up.ID || got.FullName != "apache/devlake" {
		t.Fatalf("rename lookup: %+v", got)
	}
	list, err := s.Repos().List(ctx, w.ID)
	must(t, err)
	if len(list) != 2 {
		t.Fatalf("want 2 repos, got %d", len(list))
	}
	f, _ := s.Repos().Get(ctx, fork.ID)
	if f.UpstreamRepoID != up.ID {
		t.Fatal("upstream link lost")
	}
}

func testItems(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	it := &domain.Item{WorkspaceID: w.ID, Kind: domain.KindChange, Title: "fix(gitlab): pagination", Conditions: domain.Conditions{}}
	it.Conditions.Set(domain.CondNeedsYou, true, "pending", "", time.Now())
	must(t, s.Items().Create(ctx, it))
	is := &domain.Item{WorkspaceID: w.ID, Kind: domain.KindIssue, Title: "Pagination broken"}
	must(t, s.Items().Create(ctx, is))
	list, err := s.Items().List(ctx, store.ItemFilter{WorkspaceID: w.ID, Condition: domain.CondNeedsYou})
	must(t, err)
	if len(list) != 1 || list[0].ID != it.ID {
		t.Fatalf("condition filter: %+v", list)
	}
	list, err = s.Items().List(ctx, store.ItemFilter{WorkspaceID: w.ID, Kind: domain.KindIssue})
	must(t, err)
	if len(list) != 1 || list[0].ID != is.ID {
		t.Fatal("kind filter")
	}
	list, err = s.Items().List(ctx, store.ItemFilter{WorkspaceID: w.ID, Query: "pagination"})
	must(t, err)
	if len(list) != 2 {
		t.Fatalf("query filter: %d", len(list))
	}
	must(t, s.Items().Link(ctx, &domain.ItemLink{WorkspaceID: w.ID, FromItem: it.ID, ToItem: is.ID, Kind: domain.LinkFixes}))
	links, err := s.Items().Links(ctx, is.ID)
	must(t, err)
	if len(links) != 1 || links[0].Kind != domain.LinkFixes {
		t.Fatal("links")
	}
	it.Title = "changed"
	must(t, s.Items().Update(ctx, it))
	got, _ := s.Items().Get(ctx, it.ID)
	if got.Title != "changed" || !got.Conditions.True(domain.CondNeedsYou) {
		t.Fatal("update")
	}
	if _, err := s.Items().Get(ctx, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("not found")
	}
}

func testLandings(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	r := repo(t, s, w, "me/devlake", 2, domain.RoleFork)
	it := &domain.Item{WorkspaceID: w.ID, Kind: domain.KindChange, Title: "x"}
	must(t, s.Items().Create(ctx, it))
	l := &domain.Landing{WorkspaceID: w.ID, ItemID: it.ID, RepoID: r.ID, Number: 7, Kind: domain.LandingPR, Side: domain.SideFork, State: domain.StateOpen, HeadRepo: "me/devlake", HeadRef: "fix-x", HeadSHA: "aaa", Confirmed: true}
	must(t, s.Landings().Upsert(ctx, l))
	l2 := &domain.Landing{WorkspaceID: w.ID, RepoID: r.ID, Number: 7, Kind: domain.LandingPR, Side: domain.SideFork, State: domain.StateMerged, HeadRepo: "me/devlake", HeadRef: "fix-x", HeadSHA: "bbb", Confirmed: true}
	must(t, s.Landings().Upsert(ctx, l2))
	if l2.ID != l.ID || l2.ItemID != it.ID {
		t.Fatal("upsert must keep id and item")
	}
	found, err := s.Landings().FindByHead(ctx, w.ID, "ME/devlake", "fix-x")
	must(t, err)
	if len(found) != 1 || found[0].State != domain.StateMerged {
		t.Fatal("find by head")
	}
	must(t, s.Landings().AddHead(ctx, &domain.LandingHead{LandingID: l.ID, SHA: "aaa", Cause: "opened"}))
	must(t, s.Landings().AddHead(ctx, &domain.LandingHead{LandingID: l.ID, SHA: "aaa", Cause: "poll"}))
	must(t, s.Landings().AddHead(ctx, &domain.LandingHead{LandingID: l.ID, SHA: "bbb", Cause: "push"}))
	heads, _ := s.Landings().Heads(ctx, l.ID)
	if len(heads) != 2 {
		t.Fatalf("heads: %d", len(heads))
	}
	it2 := &domain.Item{WorkspaceID: w.ID, Kind: domain.KindChange, Title: "y"}
	must(t, s.Items().Create(ctx, it2))
	must(t, s.Landings().Move(ctx, l.ID, it2.ID))
	ls, _ := s.Landings().ListByItem(ctx, it2.ID)
	if len(ls) != 1 {
		t.Fatal("move")
	}
}

func testRevisions(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	it := &domain.Item{WorkspaceID: w.ID, Kind: domain.KindChange, Title: "x"}
	must(t, s.Items().Create(ctx, it))
	must(t, s.Revisions().Create(ctx, &domain.Revision{WorkspaceID: w.ID, ChangeID: it.ID, HeadSHA: "a", CommitSHAs: []string{"a"}, PatchIDs: []string{"p1"}}))
	must(t, s.Revisions().Create(ctx, &domain.Revision{WorkspaceID: w.ID, ChangeID: it.ID, HeadSHA: "b", CommitSHAs: []string{"b"}, PatchIDs: []string{"p1"}}))
	latest, err := s.Revisions().Latest(ctx, it.ID)
	must(t, err)
	if latest.Seq != 2 || latest.HeadSHA != "b" || latest.PatchIDs[0] != "p1" {
		t.Fatalf("latest %+v", latest)
	}
	must(t, s.Commits().Put(ctx, &domain.CommitInfo{Network: "n", SHA: "a", PatchID: "p1", FilePatchIDs: map[string]string{"x.go": "f1"}}))
	must(t, s.Commits().Put(ctx, &domain.CommitInfo{Network: "n", SHA: "c", PatchID: "p1"}))
	cs, err := s.Commits().FindByPatchID(ctx, "n", "p1")
	must(t, err)
	if len(cs) != 2 {
		t.Fatal("patch-id lookup")
	}
}

func testFeedback(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	it := &domain.Item{WorkspaceID: w.ID, Kind: domain.KindChange, Title: "x"}
	must(t, s.Items().Create(ctx, it))
	f := &domain.Feedback{WorkspaceID: w.ID, ItemID: it.ID, SourceKind: "review_comment", SourceID: "1", Body: "nit"}
	created, err := s.Feedback().Upsert(ctx, f)
	must(t, err)
	if !created {
		t.Fatal("want created")
	}
	must(t, s.Feedback().SetState(ctx, f.ID, domain.FeedbackAddressed, "rev1"))
	f2 := &domain.Feedback{WorkspaceID: w.ID, ItemID: it.ID, SourceKind: "review_comment", SourceID: "1", Body: "nit (edited)"}
	created, err = s.Feedback().Upsert(ctx, f2)
	must(t, err)
	if created || f2.State != domain.FeedbackAddressed {
		t.Fatal("update must keep state")
	}
	open, _ := s.Feedback().ListByItem(ctx, it.ID, true)
	if len(open) != 0 {
		t.Fatal("open filter")
	}
}

func testActions(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	a := &domain.Action{WorkspaceID: w.ID, Kind: "upstream.comment", Tier: domain.TierRed, Payload: []byte(`{"a":1}`), ContentHash: "h", Status: domain.ActionPending, RequestedBy: "agent:x"}
	must(t, s.Actions().Create(ctx, a))
	must(t, s.Actions().Transition(ctx, a.ID, domain.ActionPending, domain.ActionApproved))
	if err := s.Actions().Transition(ctx, a.ID, domain.ActionPending, domain.ActionApproved); !errors.Is(err, store.ErrConflict) {
		t.Fatal("transition must be conditional")
	}
	list, _ := s.Actions().List(ctx, store.ActionFilter{WorkspaceID: w.ID, Status: []domain.ActionStatus{domain.ActionApproved}})
	if len(list) != 1 || string(list[0].Payload) != `{"a":1}` {
		t.Fatal("list by status")
	}
	ap := &domain.Approval{WorkspaceID: w.ID, UserID: "u", Decision: "approve", ActionIDs: []string{a.ID}, Hashes: []string{"h"}, DecidedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	must(t, s.Approvals().Create(ctx, ap))
	got, err := s.Approvals().Get(ctx, ap.ID)
	must(t, err)
	if got.Hashes[0] != "h" {
		t.Fatal("approval roundtrip")
	}
}

func testAgentsTokens(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	a := &domain.Agent{WorkspaceID: w.ID, Name: "proj", ClientKind: domain.ClientClaudeProject}
	must(t, s.Agents().Create(ctx, a))
	sch := domain.DefaultSchedule()
	sch.WorkIntervalMinutes = 30
	a.Schedule = &sch
	must(t, s.Agents().Update(ctx, a))
	got, _ := s.Agents().Get(ctx, a.ID)
	if got.Schedule == nil || got.Schedule.WorkIntervalMinutes != 30 {
		t.Fatal("agent schedule override")
	}
	tok := &domain.Token{WorkspaceID: w.ID, AgentID: a.ID, Kind: "static", Hash: "abc", Scopes: []string{domain.ScopeItemsRead}}
	must(t, s.Tokens().Create(ctx, tok))
	gt, err := s.Tokens().GetByHash(ctx, "abc")
	must(t, err)
	if !gt.HasScope(domain.ScopeItemsRead) || gt.HasScope(domain.ScopeItemsWrite) {
		t.Fatal("scopes")
	}
	if err := s.Tokens().Create(ctx, &domain.Token{WorkspaceID: w.ID, AgentID: a.ID, Kind: "static", Hash: "abc"}); !errors.Is(err, store.ErrConflict) {
		t.Fatal("duplicate hash")
	}
}

func testWork(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	a := &domain.Agent{WorkspaceID: w.ID, Name: "a", ClientKind: domain.ClientOther}
	must(t, s.Agents().Create(ctx, a))
	now := time.Now().UTC()
	w1, err := s.Work().Enqueue(ctx, &domain.WorkItem{WorkspaceID: w.ID, AgentID: a.ID, ItemID: "i1", Reason: "review", Details: []string{"c1"}, ReadyAt: now.Add(-time.Minute)})
	must(t, err)
	w2, err := s.Work().Enqueue(ctx, &domain.WorkItem{WorkspaceID: w.ID, AgentID: a.ID, ItemID: "i1", Reason: "review", Details: []string{"c2", "c1"}, ReadyAt: now.Add(-time.Second)})
	must(t, err)
	if w1.ID != w2.ID || len(w2.Details) != 2 {
		t.Fatalf("coalesce: %+v", w2)
	}
	_, err = s.Work().Enqueue(ctx, &domain.WorkItem{WorkspaceID: w.ID, AgentID: a.ID, ItemID: "i2", Reason: "ci", ReadyAt: now.Add(time.Hour)})
	must(t, err)
	ready, _ := s.Work().Ready(ctx, a.ID, now, false, 10)
	if len(ready) != 1 {
		t.Fatalf("ready: %d", len(ready))
	}
	urgent, _ := s.Work().Ready(ctx, a.ID, now, true, 10)
	if len(urgent) != 0 {
		t.Fatal("urgent filter")
	}
	must(t, s.Work().MarkDelivered(ctx, w1.ID, "routine", "https://x", now))
	pending, _ := s.Work().PendingPush(ctx, now)
	if len(pending) != 0 {
		t.Fatal("delivered items are not pending push")
	}
	must(t, s.Work().SetStatus(ctx, w1.ID, domain.WorkDone))
	ready, _ = s.Work().Ready(ctx, a.ID, now, false, 10)
	if len(ready) != 0 {
		t.Fatal("done items are not ready")
	}
}

func testLeases(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	it := &domain.Item{WorkspaceID: w.ID, Kind: domain.KindChange, Title: "x"}
	must(t, s.Items().Create(ctx, it))
	now := time.Now()
	must(t, s.Sessions().Claim(ctx, &domain.Lease{WorkspaceID: w.ID, ItemID: it.ID, AgentID: "a1", ExpiresAt: now.Add(time.Minute)}, now))
	if err := s.Sessions().Claim(ctx, &domain.Lease{WorkspaceID: w.ID, ItemID: it.ID, AgentID: "a2", ExpiresAt: now.Add(time.Minute)}, now); !errors.Is(err, store.ErrConflict) {
		t.Fatal("second claim must conflict")
	}
	// expired lease can be taken over
	must(t, s.Sessions().Claim(ctx, &domain.Lease{WorkspaceID: w.ID, ItemID: it.ID, AgentID: "a2", ExpiresAt: now.Add(3 * time.Minute)}, now.Add(2*time.Minute)))
	l, err := s.Sessions().Lease(ctx, it.ID, now.Add(2*time.Minute))
	must(t, err)
	if l.AgentID != "a2" {
		t.Fatal("takeover")
	}
}

func testEvents(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	ok, err := s.Events().Append(ctx, &domain.Event{WorkspaceID: w.ID, Source: "webhook", Type: "pull_request", DedupKey: "d1"})
	must(t, err)
	if !ok {
		t.Fatal("append")
	}
	ok, err = s.Events().Append(ctx, &domain.Event{WorkspaceID: w.ID, Source: "webhook", Type: "pull_request", DedupKey: "d1"})
	must(t, err)
	if ok {
		t.Fatal("dedup")
	}
	_, err = s.Events().Append(ctx, &domain.Event{WorkspaceID: w.ID, Source: "poll", Type: "x", ItemID: "i"})
	must(t, err)
	evs, _ := s.Events().List(ctx, store.EventFilter{WorkspaceID: w.ID, ItemID: "i"})
	if len(evs) != 1 {
		t.Fatal("filter by item")
	}
}

func testPauses(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	now := time.Now().UTC()
	must(t, s.Pauses().Create(ctx, &domain.Pause{WorkspaceID: w.ID, Start: now.Add(-time.Hour), End: now.Add(time.Hour), Note: "vacation"}))
	p, err := s.Pauses().Active(ctx, w.ID, now)
	must(t, err)
	if p.Note != "vacation" {
		t.Fatal("active pause")
	}
	if _, err := s.Pauses().Active(ctx, w.ID, now.Add(2*time.Hour)); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("pause should be over")
	}
}

func testTargets(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	r := repo(t, s, w, "me/devlake", 2, domain.RoleFork)
	tg := &domain.IntegrationTarget{WorkspaceID: w.ID, RepoID: r.ID, Branch: "integration", BaseRef: "upstream/main"}
	must(t, s.Targets().Upsert(ctx, tg))
	must(t, s.Targets().SetDesired(ctx, tg.ID, []string{"c1", "c2"}, 0))
	if err := s.Targets().SetDesired(ctx, tg.ID, []string{"c1"}, 0); !errors.Is(err, store.ErrConflict) {
		t.Fatal("stale version must conflict")
	}
	got, _ := s.Targets().Get(ctx, tg.ID)
	if got.DesiredVersion != 1 || len(got.DesiredSet) != 2 || got.BuildMode != domain.BuildMerge {
		t.Fatalf("target %+v", got)
	}
}

func testTxRollback(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	boom := errors.New("boom")
	err := s.Tx(ctx, func(tx store.Store) error {
		must(t, tx.Items().Create(ctx, &domain.Item{WorkspaceID: w.ID, Kind: domain.KindChange, Title: "rolled back"}))
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal("tx error")
	}
	list, _ := s.Items().List(ctx, store.ItemFilter{WorkspaceID: w.ID})
	if len(list) != 0 {
		t.Fatal("rollback")
	}
}

func testOAuth(t *testing.T, s store.Store) {
	ctx := context.Background()
	w := ws(t, s)
	c := &domain.OAuthClient{WorkspaceID: w.ID, Name: "Claude", RedirectURIs: []string{"https://claude.ai/cb"}}
	must(t, s.OAuth().CreateClient(ctx, c))
	got, err := s.OAuth().GetClient(ctx, c.ID)
	must(t, err)
	if got.RedirectURIs[0] != "https://claude.ai/cb" {
		t.Fatal("client roundtrip")
	}
	must(t, s.OAuth().PutCode(ctx, &domain.OAuthCode{CodeHash: "h", WorkspaceID: w.ID, ClientID: c.ID, AgentID: "a", ExpiresAt: time.Now().Add(time.Minute)}))
	if _, err := s.OAuth().TakeCode(ctx, "h"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OAuth().TakeCode(ctx, "h"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("code must be single use")
	}
}
