package tracker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/bus"
	"github.com/Bermos/upstreamr/internal/config"
	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/forge/github"
	"github.com/Bermos/upstreamr/internal/store"
)

// syncRun is one sync pass over a workspace.
type syncRun struct {
	t        *Tracker
	ws       string
	gh       *github.Client
	login    string
	members  map[string]bool // lower-case logins of workspace members
	touched  map[string]bool // item ids changed in this run
	settings domain.WorkspaceSettings
}

func (s *syncRun) loadMembers(ctx context.Context) error {
	ms, err := s.t.Store.Workspaces().Members(ctx, s.ws)
	if err != nil {
		return err
	}
	s.members = map[string]bool{strings.ToLower(s.login): true}
	for _, m := range ms {
		s.members[strings.ToLower(m.Login)] = true
	}
	w, err := s.t.Store.Workspaces().Get(ctx, s.ws)
	if err != nil {
		return err
	}
	s.settings = w.Settings
	return nil
}

// ensureRepos resolves configured repos and integration targets to forge ids
// and refreshes names of known repos (renames).
func (s *syncRun) ensureRepos(ctx context.Context) error {
	w, err := s.t.Store.Workspaces().Get(ctx, s.ws)
	if err != nil {
		return err
	}
	if w.Name == s.t.Cfg.Workspace {
		// upstreams first so forks can link to them
		ordered := append([]config.RepoConfig{}, s.t.Cfg.Repos...)
		for pass := 0; pass < 2; pass++ {
			for _, rc := range ordered {
				isUp := rc.Role == string(domain.RoleUpstream)
				if (pass == 0) != isUp {
					continue
				}
				if _, err := ResolveRepo(ctx, s.t.Store, s.gh, s.ws, config.Normalize(rc.Name), domain.RepoRole(rc.Role), config.Normalize(rc.Upstream)); err != nil {
					s.t.Log.Warn("resolve repo", "repo", rc.Name, "err", err)
				}
			}
		}
		for _, ic := range s.t.Cfg.Integration {
			r, err := s.t.Store.Repos().GetByName(ctx, s.ws, config.Normalize(ic.Repo))
			if err != nil {
				s.t.Log.Warn("integration target repo not found", "repo", ic.Repo)
				continue
			}
			base := ic.Base
			if base == "" {
				base = "upstream/" + defaultBranchOfUpstream(ctx, s.t.Store, r)
			}
			tg := &domain.IntegrationTarget{WorkspaceID: s.ws, RepoID: r.ID, Branch: ic.Branch, BaseRef: base, Environment: ic.Environment, BuildMode: domain.BuildMode(ic.Build), Reconcile: ic.Reconcile}
			if err := s.t.Store.Targets().Upsert(ctx, tg); err != nil {
				return err
			}
		}
	}
	// refresh names (renames keep forge ids)
	repos, err := s.t.Store.Repos().List(ctx, s.ws)
	if err != nil {
		return err
	}
	for _, r := range repos {
		gr, err := s.gh.GetRepoByID(ctx, r.ForgeRepoID)
		if err != nil {
			continue
		}
		if gr.FullName != r.FullName || gr.DefaultBranch != r.DefaultBranch {
			r.FullName, r.DefaultBranch, r.CloneURL, r.HTMLURL = gr.FullName, gr.DefaultBranch, gr.CloneURL, gr.HTMLURL
			if err := s.t.Store.Repos().Upsert(ctx, &r); err != nil {
				return err
			}
		}
	}
	return nil
}

func defaultBranchOfUpstream(ctx context.Context, st store.Store, fork *domain.Repo) string {
	if fork.UpstreamRepoID != "" {
		if up, err := st.Repos().Get(ctx, fork.UpstreamRepoID); err == nil && up.DefaultBranch != "" {
			return up.DefaultBranch
		}
	}
	return "main"
}

// ResolveRepo looks up a repo on GitHub and stores it with its forge id.
// For a fork without a declared upstream, the GitHub parent is used and
// added as an upstream.
func ResolveRepo(ctx context.Context, st store.Store, gh *github.Client, ws, fullName string, role domain.RepoRole, upstream string) (*domain.Repo, error) {
	gr, err := gh.GetRepo(ctx, fullName)
	if err != nil {
		return nil, err
	}
	r := &domain.Repo{WorkspaceID: ws, Forge: "github", ForgeRepoID: gr.ID, FullName: gr.FullName, Role: role, DefaultBranch: gr.DefaultBranch, CloneURL: gr.CloneURL, HTMLURL: gr.HTMLURL}
	if role == domain.RoleFork {
		if upstream == "" && gr.Parent != nil {
			upstream = gr.Parent.FullName
		}
		if upstream != "" {
			up, err := st.Repos().GetByName(ctx, ws, upstream)
			if errors.Is(err, store.ErrNotFound) {
				up, err = ResolveRepo(ctx, st, gh, ws, upstream, domain.RoleUpstream, "")
			}
			if err != nil {
				return nil, fmt.Errorf("upstream %s: %w", upstream, err)
			}
			r.UpstreamRepoID = up.ID
		}
	}
	if existing, err := st.Repos().GetByForgeID(ctx, ws, "github", gr.ID); err == nil {
		r.LastSyncedAt = existing.LastSyncedAt
		if r.UpstreamRepoID == "" {
			r.UpstreamRepoID = existing.UpstreamRepoID
		}
	}
	if err := st.Repos().Upsert(ctx, r); err != nil {
		return nil, err
	}
	return r, nil
}

// syncRepo pulls PRs and issues of one repo into the ledger.
func (s *syncRun) syncRepo(ctx context.Context, r domain.Repo) error {
	started := time.Now().UTC()
	since := r.LastSyncedAt.Add(-10 * time.Minute)
	if r.LastSyncedAt.IsZero() {
		since = time.Time{}
	}
	creator := ""
	if r.Role == domain.RoleUpstream {
		// upstream: only what the developer opened
		creator = s.login
	}
	issues, err := s.gh.ListIssues(ctx, r.FullName, creator, since, nil)
	if err != nil {
		return err
	}
	// issues first, so PRs can link to the issues they fix
	for _, is := range issues {
		if !is.IsPull() {
			if err := s.upsertIssue(ctx, r, &is); err != nil {
				return err
			}
		}
	}
	for _, is := range issues {
		if !is.IsPull() {
			continue
		}
		p, err := s.gh.GetPull(ctx, r.FullName, is.Number, nil)
		if err != nil {
			s.t.Log.Warn("get pull", "repo", r.FullName, "n", is.Number, "err", err)
			continue
		}
		if err := s.upsertPull(ctx, r, p); err != nil {
			return err
		}
	}
	// open landings get CI and feedback refreshed every pass, because review
	// comments and checks don't always bump the issue's updated_at.
	open, err := s.t.Store.Landings().ListByRepo(ctx, r.ID, true)
	if err != nil {
		return err
	}
	seen := map[int]bool{}
	for _, is := range issues {
		seen[is.Number] = true
	}
	for _, l := range open {
		if seen[l.Number] || l.Kind != domain.LandingPR {
			continue
		}
		if err := s.refreshPRDetails(ctx, r, &l, false); err != nil {
			s.t.Log.Warn("refresh pr", "repo", r.FullName, "n", l.Number, "err", err)
		}
	}
	return s.t.Store.Repos().MarkSynced(ctx, r.ID, started)
}

func side(r domain.Repo) domain.Side {
	if r.Role == domain.RoleFork {
		return domain.SideFork
	}
	return domain.SideUpstream
}

func prState(p *github.Pull) domain.LandingState {
	switch {
	case p.Merged || p.MergedAt != nil:
		return domain.StateMerged
	case p.State == "closed":
		return domain.StateClosed
	case p.Draft:
		return domain.StateDraft
	default:
		return domain.StateOpen
	}
}

func tp(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// upsertPull records a PR as a landing and links it to an item.
func (s *syncRun) upsertPull(ctx context.Context, r domain.Repo, p *github.Pull) error {
	st := s.t.Store
	headRepo := ""
	if p.Head.Repo != nil {
		headRepo = p.Head.Repo.FullName
	}
	l := &domain.Landing{
		WorkspaceID: s.ws, RepoID: r.ID, Number: p.Number, Kind: domain.LandingPR, Side: side(r),
		State: prState(p), Title: p.Title, Author: p.User.Login, URL: p.HTMLURL,
		HeadRepo: headRepo, HeadRef: p.Head.Ref, HeadSHA: p.Head.SHA, BaseRef: p.Base.Ref, MergeSHA: p.MergeCommitSHA,
		Confirmed: true, ForgeCreated: p.CreatedAt, ForgeUpdated: p.UpdatedAt, ForgeClosedAt: tp(p.ClosedAt),
	}
	if !l.State.IsMerged() {
		l.MergeSHA = ""
	}
	existing, err := st.Landings().GetByNumber(ctx, r.ID, p.Number)
	var prev *domain.Landing
	if err == nil {
		prev = existing
		l.ItemID = existing.ItemID
		l.Role = existing.Role
		l.Confirmed = existing.Confirmed
		l.LinkEvidence = existing.LinkEvidence
		l.ReviewState = existing.ReviewState
		l.CIState = existing.CIState
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if l.ItemID == "" {
		itemID, evidence, confirmed, err := s.linkNewPull(ctx, r, l)
		if err != nil {
			return err
		}
		l.ItemID, l.LinkEvidence, l.Confirmed = itemID, evidence, confirmed
	}
	if err := st.Landings().Upsert(ctx, l); err != nil {
		return err
	}
	cause := "poll"
	if prev == nil {
		cause = "opened"
	} else if prev.HeadSHA != l.HeadSHA {
		cause = "push"
	}
	if l.HeadSHA != "" {
		if err := st.Landings().AddHead(ctx, &domain.LandingHead{LandingID: l.ID, SHA: l.HeadSHA, Cause: cause}); err != nil {
			return err
		}
	}
	s.touched[l.ItemID] = true
	// events for state changes
	if prev == nil {
		s.event(ctx, l.ItemID, "landing.opened", l, fmt.Sprintf("landing:%s:opened", l.ID))
	} else {
		if prev.State != l.State {
			s.event(ctx, l.ItemID, "landing."+string(l.State), l, fmt.Sprintf("landing:%s:%s:%d", l.ID, l.State, l.ForgeUpdated.Unix()))
			if l.Side == domain.SideUpstream && (l.State == domain.StateMerged || l.State == domain.StateClosed) {
				s.t.Signals.Signal(ctx, s.ws, l.ItemID, "upstream "+string(l.State), []string{l.URL}, false)
			}
		}
		if prev.HeadSHA != l.HeadSHA {
			s.event(ctx, l.ItemID, "landing.push", map[string]string{"landing": l.ID, "from": prev.HeadSHA, "to": l.HeadSHA}, fmt.Sprintf("landing:%s:head:%s", l.ID, l.HeadSHA))
		}
	}
	s.linkFixes(ctx, r, l, p.Body)
	if prev == nil || !prev.ForgeUpdated.Equal(l.ForgeUpdated) || l.State == domain.StateOpen || l.State == domain.StateDraft {
		return s.refreshPRDetails(ctx, r, l, prev == nil)
	}
	return nil
}

// linkNewPull decides which item a newly seen PR belongs to (section 7.1).
func (s *syncRun) linkNewPull(ctx context.Context, r domain.Repo, l *domain.Landing) (string, string, bool, error) {
	st := s.t.Store
	if l.HeadRepo != "" && l.HeadRef != "" {
		matches, err := st.Landings().FindByHead(ctx, s.ws, l.HeadRepo, l.HeadRef)
		if err != nil {
			return "", "", false, err
		}
		for _, m := range matches {
			if m.Kind != domain.LandingPR {
				continue
			}
			if l.Side == domain.SideUpstream && m.Side == domain.SideFork {
				return m.ItemID, fmt.Sprintf("same head branch %s:%s as fork PR #%d", l.HeadRepo, l.HeadRef, m.Number), true, nil
			}
			if l.Side == domain.SideFork && m.Side == domain.SideUpstream {
				return m.ItemID, fmt.Sprintf("same head branch %s:%s as upstream PR #%d", l.HeadRepo, l.HeadRef, m.Number), true, nil
			}
			if l.Side == m.Side && m.Number != l.Number && (m.State == domain.StateClosed) {
				// reopened as a new PR on the same branch: offer the link
				return m.ItemID, fmt.Sprintf("same head branch as closed #%d", m.Number), false, nil
			}
		}
	}
	it := &domain.Item{
		WorkspaceID: s.ws, Kind: domain.KindChange, Title: l.Title, Category: Categorize(s.settings.Categories, l.Title),
		CreatedBy: "sync", Conditions: domain.Conditions{}, Stage: domain.StageReview, StageSince: time.Now().UTC(),
	}
	if err := st.Items().Create(ctx, it); err != nil {
		return "", "", false, err
	}
	s.event(ctx, it.ID, "item.created", map[string]string{"from": l.URL}, "")
	return it.ID, "new", true, nil
}

var fixesRe = regexp.MustCompile(`(?i)\b(?:fix|fixes|fixed|close|closes|closed|resolve|resolves|resolved)\s*:?\s+(?:([\w.-]+/[\w.-]+)#|https://github\.com/([\w.-]+/[\w.-]+)/issues/|#)(\d+)`)

// linkFixes links a change to issues its PR body says it fixes.
func (s *syncRun) linkFixes(ctx context.Context, r domain.Repo, l *domain.Landing, body string) {
	for _, m := range fixesRe.FindAllStringSubmatch(body, -1) {
		repoName := r.FullName
		if m[1] != "" {
			repoName = m[1]
		} else if m[2] != "" {
			repoName = m[2]
		}
		n, _ := strconv.Atoi(m[3])
		target, err := s.t.Store.Repos().GetByName(ctx, s.ws, repoName)
		if err != nil {
			continue
		}
		il, err := s.t.Store.Landings().GetByNumber(ctx, target.ID, n)
		if err != nil || il.Kind != domain.LandingIssue || il.ItemID == l.ItemID {
			continue
		}
		_ = s.t.Store.Items().Link(ctx, &domain.ItemLink{WorkspaceID: s.ws, FromItem: l.ItemID, ToItem: il.ItemID, Kind: domain.LinkFixes})
		s.touched[il.ItemID] = true
	}
}

// refreshPRDetails updates reviews, comments and CI of a PR.
func (s *syncRun) refreshPRDetails(ctx context.Context, r domain.Repo, l *domain.Landing, first bool) error {
	st := s.t.Store
	reviews, err := s.gh.ListReviews(ctx, r.FullName, l.Number)
	if err != nil {
		return err
	}
	l.ReviewState = reviewState(reviews)
	var newFB []string
	for _, rv := range reviews {
		if !s.isFeedbackAuthor(l, rv.User) || rv.State == "PENDING" || rv.State == "DISMISSED" || rv.State == "APPROVED" && strings.TrimSpace(rv.Body) == "" {
			continue
		}
		if rv.State == "COMMENTED" && strings.TrimSpace(rv.Body) == "" {
			continue // inline comments arrive separately
		}
		body := rv.Body
		if rv.State == "CHANGES_REQUESTED" {
			body = "[changes requested] " + body
		}
		if id, ok := s.feedback(ctx, l, "review", strconv.FormatInt(rv.ID, 10), rv.User.Login, body, rv.HTMLURL, "", 0, rv.SubmittedAt); ok {
			newFB = append(newFB, id)
		}
	}
	rcs, err := s.gh.ListReviewComments(ctx, r.FullName, l.Number)
	if err != nil {
		return err
	}
	for _, c := range rcs {
		if !s.isFeedbackAuthor(l, c.User) {
			continue
		}
		if id, ok := s.feedback(ctx, l, "review_comment", strconv.FormatInt(c.ID, 10), c.User.Login, c.Body, c.HTMLURL, c.Path, c.Line, c.CreatedAt); ok {
			newFB = append(newFB, id)
		}
	}
	ics, err := s.gh.ListIssueComments(ctx, r.FullName, l.Number)
	if err != nil {
		return err
	}
	for _, c := range ics {
		if !s.isFeedbackAuthor(l, c.User) {
			continue
		}
		if id, ok := s.feedback(ctx, l, "issue_comment", strconv.FormatInt(c.ID, 10), c.User.Login, c.Body, c.HTMLURL, "", 0, c.CreatedAt); ok {
			newFB = append(newFB, id)
		}
	}
	// CI on the head SHA, checked in the repo the PR targets
	if (l.State == domain.StateOpen || l.State == domain.StateDraft) && l.HeadSHA != "" {
		ci, runs, err := s.gh.CIState(ctx, r.FullName, l.HeadSHA)
		if err == nil {
			prevCI := l.CIState
			l.CIState = ci
			if ci == "failure" && prevCI != "failure" && l.Side == domain.SideUpstream {
				var failed []string
				for _, run := range runs {
					if run.Conclusion == "failure" || run.Conclusion == "timed_out" {
						failed = append(failed, run.Name)
					}
				}
				body := "Upstream CI failed on " + short(l.HeadSHA) + ": " + strings.Join(failed, ", ")
				if id, ok := s.feedback(ctx, l, "check", l.ID+":"+l.HeadSHA, "ci", body, l.URL+"/checks", "", 0, time.Now().UTC()); ok {
					newFB = append(newFB, id)
				}
			}
		}
	}
	if err := st.Landings().Upsert(ctx, l); err != nil {
		return err
	}
	s.touched[l.ItemID] = true
	if len(newFB) > 0 && !first || len(newFB) > 0 && l.Side == domain.SideUpstream {
		reason := "new feedback"
		if l.Side == domain.SideUpstream {
			reason = "upstream feedback"
		}
		s.t.Signals.Signal(ctx, s.ws, l.ItemID, reason, newFB, false)
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// isFeedbackAuthor decides whose comments become feedback items. Upstream:
// everyone but the developer and bots. Fork: only people outside the
// workspace, because agents usually post as the developer there.
func (s *syncRun) isFeedbackAuthor(l *domain.Landing, u github.User) bool {
	if u.IsBot() {
		return false
	}
	return !s.members[strings.ToLower(u.Login)]
}

func reviewState(reviews []github.Review) string {
	latest := map[string]string{}
	for _, r := range reviews {
		if r.State == "COMMENTED" || r.State == "PENDING" {
			if _, ok := latest[r.User.Login]; !ok {
				latest[r.User.Login] = "commented"
			}
			continue
		}
		latest[r.User.Login] = strings.ToLower(r.State)
	}
	state := "none"
	for _, v := range latest {
		switch v {
		case "changes_requested":
			return "changes_requested"
		case "approved":
			state = "approved"
		case "commented":
			if state == "none" {
				state = "commented"
			}
		}
	}
	return state
}

func (s *syncRun) feedback(ctx context.Context, l *domain.Landing, kind, sourceID, author, body, url, path string, line int, at time.Time) (string, bool) {
	f := &domain.Feedback{WorkspaceID: s.ws, ItemID: l.ItemID, LandingID: l.ID, SourceKind: kind, SourceID: sourceID, Author: author, Body: body, URL: url, Path: path, Line: line, CreatedAt: at}
	created, err := s.t.Store.Feedback().Upsert(ctx, f)
	if err != nil {
		s.t.Log.Warn("feedback upsert", "err", err)
		return "", false
	}
	if created {
		s.event(ctx, l.ItemID, "feedback.new", map[string]string{"id": f.ID, "kind": kind, "author": author, "url": url}, "feedback:"+f.ID)
	}
	return f.ID, created
}

// upsertIssue records an issue as a landing.
func (s *syncRun) upsertIssue(ctx context.Context, r domain.Repo, is *github.Issue) error {
	st := s.t.Store
	state := domain.StateOpen
	if is.State == "closed" {
		state = domain.StateClosed
	}
	l := &domain.Landing{
		WorkspaceID: s.ws, RepoID: r.ID, Number: is.Number, Kind: domain.LandingIssue, Side: side(r),
		State: state, StateReason: is.StateReason, Title: is.Title, Author: is.User.Login, URL: is.HTMLURL,
		Confirmed: true, ForgeCreated: is.CreatedAt, ForgeUpdated: is.UpdatedAt, ForgeClosedAt: tp(is.ClosedAt),
	}
	existing, err := st.Landings().GetByNumber(ctx, r.ID, is.Number)
	var prev *domain.Landing
	if err == nil {
		prev = existing
		l.ItemID, l.Role, l.Confirmed, l.LinkEvidence = existing.ItemID, existing.Role, existing.Confirmed, existing.LinkEvidence
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if l.ItemID == "" {
		itemID, evidence := s.linkNewIssue(ctx, r, is)
		if itemID == "" {
			it := &domain.Item{WorkspaceID: s.ws, Kind: domain.KindIssue, Title: is.Title, Category: Categorize(s.settings.Categories, is.Title),
				CreatedBy: "sync", Conditions: domain.Conditions{}, Stage: domain.StageIssueFork, StageSince: time.Now().UTC()}
			if err := st.Items().Create(ctx, it); err != nil {
				return err
			}
			itemID, evidence = it.ID, "new"
			s.event(ctx, it.ID, "item.created", map[string]string{"from": is.HTMLURL}, "")
		}
		l.ItemID, l.LinkEvidence = itemID, evidence
	}
	if err := st.Landings().Upsert(ctx, l); err != nil {
		return err
	}
	s.touched[l.ItemID] = true
	if prev == nil {
		s.event(ctx, l.ItemID, "landing.opened", l, fmt.Sprintf("landing:%s:opened", l.ID))
	} else if prev.State != l.State {
		s.event(ctx, l.ItemID, "landing."+string(l.State), l, fmt.Sprintf("landing:%s:%s:%d", l.ID, l.State, l.ForgeUpdated.Unix()))
	}
	if prev == nil || !prev.ForgeUpdated.Equal(l.ForgeUpdated) {
		comments, err := s.gh.ListIssueComments(ctx, r.FullName, is.Number)
		if err != nil {
			return err
		}
		var newFB []string
		for _, c := range comments {
			if !s.isFeedbackAuthor(l, c.User) {
				continue
			}
			if id, ok := s.feedback(ctx, l, "issue_comment", strconv.FormatInt(c.ID, 10), c.User.Login, c.Body, c.HTMLURL, "", 0, c.CreatedAt); ok {
				newFB = append(newFB, id)
			}
		}
		// a reply from the developer answers earlier feedback on issues
		lastSelf := time.Time{}
		for _, c := range comments {
			if s.members[strings.ToLower(c.User.Login)] && c.CreatedAt.After(lastSelf) {
				lastSelf = c.CreatedAt
			}
		}
		if !lastSelf.IsZero() {
			fbs, _ := st.Feedback().ListByItem(ctx, l.ItemID, true)
			for _, f := range fbs {
				if f.LandingID == l.ID && f.SourceKind == "issue_comment" && f.CreatedAt.Before(lastSelf) && f.State == domain.FeedbackOpen {
					_ = st.Feedback().SetState(ctx, f.ID, domain.FeedbackAddressed, "")
				}
			}
		}
		if len(newFB) > 0 && (prev != nil || l.Side == domain.SideUpstream) {
			s.t.Signals.Signal(ctx, s.ws, l.ItemID, "issue comment", newFB, false)
		}
	}
	return nil
}

var issueRefRe = regexp.MustCompile(`https://github\.com/([\w.-]+/[\w.-]+)/issues/(\d+)`)

// linkNewIssue links an upstream issue to a tracked fork issue when its body
// references it, or the other way round.
func (s *syncRun) linkNewIssue(ctx context.Context, r domain.Repo, is *github.Issue) (string, string) {
	for _, m := range issueRefRe.FindAllStringSubmatch(is.Body, -1) {
		target, err := s.t.Store.Repos().GetByName(ctx, s.ws, m[1])
		if err != nil || target.ID == r.ID {
			continue
		}
		n, _ := strconv.Atoi(m[2])
		if l, err := s.t.Store.Landings().GetByNumber(ctx, target.ID, n); err == nil && l.Kind == domain.LandingIssue {
			return l.ItemID, "references " + m[0]
		}
	}
	return "", ""
}

func (s *syncRun) event(ctx context.Context, itemID, typ string, payload any, dedup string) {
	b, _ := json.Marshal(payload)
	_, err := s.t.Store.Events().Append(ctx, &domain.Event{WorkspaceID: s.ws, Source: "sync", Type: typ, ItemID: itemID, Payload: b, DedupKey: dedup})
	if err != nil {
		s.t.Log.Warn("event append", "err", err)
	}
}

// pollNotifications is the upstream doorbell (section 8.2).
func (t *Tracker) pollNotifications(ctx context.Context) {
	if t.Cfg.Sync.Disabled {
		return
	}
	wss, err := t.Store.Workspaces().List(ctx)
	if err != nil {
		return
	}
	for _, w := range wss {
		t.mu.Lock()
		ns, ok := t.notifCond[w.ID]
		if !ok {
			ns = &notifState{}
			t.notifCond[w.ID] = ns
		}
		due := time.Now().After(ns.next)
		t.mu.Unlock()
		if !due {
			continue
		}
		gh, _, err := t.Creds.Client(ctx, w.ID)
		if err != nil {
			t.mu.Lock()
			ns.next = time.Now().Add(t.Cfg.Sync.NotificationsInterval)
			t.mu.Unlock()
			continue
		}
		cond := &github.Cond{LastModified: ns.modified}
		threads, err := gh.Notifications(ctx, cond)
		interval := t.Cfg.Sync.NotificationsInterval
		if cond.PollInterval > interval {
			interval = cond.PollInterval
		}
		t.mu.Lock()
		ns.next = time.Now().Add(interval)
		if err == nil || errors.Is(err, github.ErrNotModified) {
			ns.modified = cond.LastModified
		}
		t.mu.Unlock()
		if err != nil {
			if !errors.Is(err, github.ErrNotModified) {
				t.Log.Warn("notifications", "err", err)
			}
			continue
		}
		for _, th := range threads {
			r, err := t.Store.Repos().GetByForgeID(ctx, w.ID, "github", th.Repository.ID)
			if err != nil {
				continue
			}
			t.MarkDirty(r.ID)
		}
	}
}

// RecordWebhook handles a verified GitHub webhook delivery: it is written to
// the event log (deduplicated by delivery id) and the repo is marked dirty.
func (t *Tracker) RecordWebhook(ctx context.Context, delivery, eventType string, body []byte) error {
	var env struct {
		Repository struct {
			ID int64 `json:"id"`
		} `json:"repository"`
	}
	_ = json.Unmarshal(body, &env)
	if env.Repository.ID == 0 {
		return nil
	}
	wss, err := t.Store.Workspaces().List(ctx)
	if err != nil {
		return err
	}
	for _, w := range wss {
		r, err := t.Store.Repos().GetByForgeID(ctx, w.ID, "github", env.Repository.ID)
		if err != nil {
			continue
		}
		small, _ := json.Marshal(map[string]any{"event": eventType, "repo": r.FullName, "delivery": delivery})
		if _, err := t.Store.Events().Append(ctx, &domain.Event{WorkspaceID: w.ID, Source: "webhook", Type: "github." + eventType, Payload: small, DedupKey: "gh-delivery:" + delivery + ":" + w.ID}); err != nil {
			return err
		}
		t.MarkDirty(r.ID)
		if eventType == "push" {
			t.mu.Lock()
			delete(t.lastGit, networkOf(r))
			t.mu.Unlock()
		}
	}
	return nil
}

func publishItems(b *bus.Bus, ws string, ids map[string]bool) {
	for id := range ids {
		b.Publish(bus.Event{Topic: "item", WorkspaceID: ws, ID: id})
	}
}
