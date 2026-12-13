package tracker

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/gitcache"
	"github.com/Bermos/upstreamr/internal/store"
)

// networkOf returns the network key of a repo: the root upstream's id.
func networkOf(r *domain.Repo) string {
	if r.UpstreamRepoID != "" {
		return r.UpstreamRepoID
	}
	return r.ID
}

// Network returns the git mirror of a repo's network, plus remote names.
func (t *Tracker) Network(ctx context.Context, r *domain.Repo) (*gitcache.Repo, error) {
	return t.Git.Open(ctx, networkOf(r))
}

// syncGit fetches mirrors for every network in the workspace and computes
// revisions and integration state.
func (s *syncRun) syncGit(ctx context.Context, force bool) error {
	if s.t.Git == nil {
		return nil
	}
	repos, err := s.t.Store.Repos().List(ctx, s.ws)
	if err != nil {
		return err
	}
	byID := map[string]*domain.Repo{}
	networks := map[string][]*domain.Repo{}
	for i := range repos {
		r := &repos[i]
		byID[r.ID] = r
		networks[networkOf(r)] = append(networks[networkOf(r)], r)
	}
	var errs []error
	for net, members := range networks {
		s.t.mu.Lock()
		last := s.t.lastGit[net]
		s.t.mu.Unlock()
		if !force && time.Since(last) < s.t.Cfg.Sync.GitInterval && !last.IsZero() {
			// still compute revisions for PRs whose head we already have
		} else {
			if err := s.fetchNetwork(ctx, net, members); err != nil {
				errs = append(errs, fmt.Errorf("fetch %s: %w", net, err))
				continue
			}
			s.t.mu.Lock()
			s.t.lastGit[net] = time.Now()
			s.t.mu.Unlock()
		}
	}
	if err := s.t.ComputeRevisions(ctx, s.ws); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (s *syncRun) fetchNetwork(ctx context.Context, net string, members []*domain.Repo) error {
	g, err := s.t.Git.Open(ctx, net)
	if err != nil {
		return err
	}
	for _, r := range members {
		remote := gitcache.RemoteName(r.ID)
		if r.Role == domain.RoleFork {
			if err := g.FetchBranches(ctx, remote, r.CloneURL); err != nil {
				return err
			}
		} else {
			branch := r.DefaultBranch
			if branch == "" {
				branch = "main"
			}
			if err := g.Fetch(ctx, remote, r.CloneURL, fmt.Sprintf("+refs/heads/%s:refs/remotes/%s/%s", branch, remote, branch)); err != nil {
				return err
			}
		}
		ls, err := s.t.Store.Landings().ListByRepo(ctx, r.ID, false)
		if err != nil {
			return err
		}
		var nums []int
		for _, l := range ls {
			if l.Kind == domain.LandingPR && l.HeadSHA != "" && !g.HasCommit(ctx, l.HeadSHA) {
				nums = append(nums, l.Number)
			}
		}
		if err := g.FetchPulls(ctx, remote, r.CloneURL, nums); err != nil {
			s.t.Log.Warn("fetch pulls", "repo", r.FullName, "err", err)
		}
	}
	return nil
}

// patchIDs returns patch identity for commits, using and filling the index.
func (t *Tracker) patchIDs(ctx context.Context, g *gitcache.Repo, shas []string) (map[string]domain.CommitInfo, error) {
	out := map[string]domain.CommitInfo{}
	var missing []string
	for _, sha := range shas {
		if c, err := t.Store.Commits().Get(ctx, g.Network, sha); err == nil {
			out[sha] = *c
		} else {
			missing = append(missing, sha)
		}
	}
	if len(missing) == 0 {
		return out, nil
	}
	computed, err := g.PatchIDs(ctx, missing)
	if err != nil {
		return nil, err
	}
	for sha, cp := range computed {
		ci := domain.CommitInfo{Network: g.Network, SHA: sha, PatchID: cp.PatchID, FilePatchIDs: cp.FilePatchIDs, Subject: cp.Subject, AuthoredAt: cp.AuthoredAt}
		if err := t.Store.Commits().Put(ctx, &ci); err != nil {
			return nil, err
		}
		out[sha] = ci
	}
	return out, nil
}

// refFor maps a target-style ref ("upstream/main", "origin/x", "x") to a
// mirror ref for the given fork.
func refFor(fork, upstream *domain.Repo, ref string) string {
	if rest, ok := strings.CutPrefix(ref, "upstream/"); ok && upstream != nil {
		return "refs/remotes/" + gitcache.RemoteName(upstream.ID) + "/" + rest
	}
	ref = strings.TrimPrefix(ref, "origin/")
	return "refs/remotes/" + gitcache.RemoteName(fork.ID) + "/" + ref
}

// ComputeRevisions records a new revision for every change whose primary PR
// head moved, and suggests links for upstream PRs that match by patch-id.
func (t *Tracker) ComputeRevisions(ctx context.Context, ws string) error {
	archived := false
	items, err := t.Store.Items().List(ctx, store.ItemFilter{WorkspaceID: ws, Kind: domain.KindChange, Archived: &archived})
	if err != nil {
		return err
	}
	repos, err := t.Store.Repos().List(ctx, ws)
	if err != nil {
		return err
	}
	byID := map[string]*domain.Repo{}
	for i := range repos {
		byID[repos[i].ID] = &repos[i]
	}
	for _, it := range items {
		ls, err := t.Store.Landings().ListByItem(ctx, it.ID)
		if err != nil {
			return err
		}
		primary := primaryPR(ls)
		if primary == nil || primary.HeadSHA == "" {
			continue
		}
		if _, err := t.Store.Revisions().FindByHead(ctx, it.ID, primary.HeadSHA); err == nil {
			continue
		}
		r := byID[primary.RepoID]
		if r == nil {
			continue
		}
		rev, err := t.buildRevision(ctx, &it, primary, r, byID)
		if err != nil {
			t.Log.Debug("revision", "item", it.ID, "err", err)
			continue
		}
		if rev == nil {
			continue
		}
		it2, err := t.Store.Items().Get(ctx, it.ID)
		if err != nil {
			return err
		}
		it2.CurrentRevisionID = rev.ID
		if err := t.Store.Items().Update(ctx, it2); err != nil {
			return err
		}
	}
	return t.suggestLinks(ctx, ws, items)
}

// primaryPR picks the landing whose head defines the change's content: an
// open fork PR, else a merged fork PR, else an upstream PR.
func primaryPR(ls []domain.Landing) *domain.Landing {
	var best *domain.Landing
	score := func(l *domain.Landing) int {
		s := 0
		if l.Side == domain.SideFork {
			s += 10
		}
		if l.State.IsOpen() {
			s += 5
		} else if l.State.IsMerged() {
			s += 3
		}
		return s
	}
	for i := range ls {
		l := &ls[i]
		if l.Kind != domain.LandingPR {
			continue
		}
		if best == nil || score(l) > score(best) || score(l) == score(best) && l.ForgeUpdated.After(best.ForgeUpdated) {
			best = l
		}
	}
	return best
}

func (t *Tracker) buildRevision(ctx context.Context, it *domain.Item, l *domain.Landing, r *domain.Repo, byID map[string]*domain.Repo) (*domain.Revision, error) {
	g, err := t.Network(ctx, r)
	if err != nil {
		return nil, err
	}
	if !g.HasCommit(ctx, l.HeadSHA) {
		return nil, nil // not fetched yet
	}
	var upstream *domain.Repo
	if r.Role == domain.RoleUpstream {
		upstream = r
	} else if r.UpstreamRepoID != "" {
		upstream = byID[r.UpstreamRepoID]
	}
	baseRef := "refs/remotes/" + gitcache.RemoteName(r.ID) + "/" + l.BaseRef
	excludes := []string{}
	if g.RevParse(ctx, baseRef) != "" {
		excludes = append(excludes, baseRef)
	}
	if upstream != nil {
		up := "refs/remotes/" + gitcache.RemoteName(upstream.ID) + "/" + upstream.DefaultBranch
		if g.RevParse(ctx, up) != "" {
			excludes = append(excludes, up)
		}
	}
	// a merged PR's base already contains it; use the merge-base of the
	// head and the base tip from before the merge by excluding only upstream.
	if l.State.IsMerged() && len(excludes) > 1 {
		excludes = excludes[1:]
	}
	if len(excludes) == 0 {
		return nil, fmt.Errorf("no base ref fetched for %s", r.FullName)
	}
	commits, err := g.RevList(ctx, l.HeadSHA, excludes...)
	if err != nil {
		return nil, err
	}
	if len(commits) == 0 || len(commits) > 500 {
		return nil, nil
	}
	infos, err := t.patchIDs(ctx, g, commits)
	if err != nil {
		return nil, err
	}
	pids := make([]string, 0, len(commits))
	for _, c := range commits {
		pids = append(pids, infos[c].PatchID)
	}
	base := g.RevParse(ctx, commits[0]+"^")
	combined := ""
	if base != "" {
		combined, _ = g.CombinedPatchID(ctx, base, l.HeadSHA)
	}
	rev := &domain.Revision{WorkspaceID: it.WorkspaceID, ChangeID: it.ID, LandingID: l.ID, HeadSHA: l.HeadSHA, BaseSHA: base, CommitSHAs: commits, PatchIDs: pids, CombinedPatchID: combined}
	if prev, err := t.Store.Revisions().Latest(ctx, it.ID); err == nil {
		if equalStrings(prev.PatchIDs, pids) || (combined != "" && prev.CombinedPatchID == combined) {
			rev.RebaseOf = prev.ID
		}
	}
	if err := t.Store.Revisions().Create(ctx, rev); err != nil {
		return nil, err
	}
	kind := "content changed"
	if rev.RebaseOf != "" {
		kind = "rebase, same content"
	}
	t.appendEvent(ctx, it.WorkspaceID, it.ID, "revision.new", map[string]any{"seq": rev.Seq, "head": rev.HeadSHA, "commits": len(commits), "kind": kind})
	return rev, nil
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// suggestLinks proposes a link when an auto-created change (from an upstream
// PR opened by hand) carries the same patches as a fork change. It never
// merges items on patch-id alone (section 7.4); the suggestion is shown on
// the dashboard and confirmed by a human or agent.
func (t *Tracker) suggestLinks(ctx context.Context, ws string, items []domain.Item) error {
	type revInfo struct {
		item     domain.Item
		rev      *domain.Revision
		fork     bool
		upstream bool
	}
	var infos []revInfo
	for _, it := range items {
		if it.CurrentRevisionID == "" {
			continue
		}
		rev, err := t.Store.Revisions().Get(ctx, it.CurrentRevisionID)
		if err != nil {
			continue
		}
		ls, _ := t.Store.Landings().ListByItem(ctx, it.ID)
		ri := revInfo{item: it, rev: rev}
		for _, l := range ls {
			if l.Side == domain.SideFork {
				ri.fork = true
			} else {
				ri.upstream = true
			}
		}
		infos = append(infos, ri)
	}
	for _, up := range infos {
		if up.fork || !up.upstream {
			continue
		}
		best, bestScore := "", 0.0
		for _, fk := range infos {
			if !fk.fork || fk.item.ID == up.item.ID {
				continue
			}
			sc := overlap(up.rev, fk.rev)
			if sc > bestScore {
				best, bestScore = fk.item.ID, sc
			}
		}
		it, err := t.Store.Items().Get(ctx, up.item.ID)
		if err != nil {
			continue
		}
		cur := it.Conditions["LinkSuggested"]
		if bestScore >= 0.5 {
			if cur.Status && cur.Reason == best {
				continue
			}
			it.Conditions.Set("LinkSuggested", true, best, fmt.Sprintf("%.0f%% of patches match", bestScore*100), time.Now().UTC())
			if err := t.Store.Items().Update(ctx, it); err != nil {
				return err
			}
			t.appendEvent(ctx, ws, it.ID, "link.suggested", map[string]any{"target": best, "score": bestScore})
		}
	}
	return nil
}

// overlap scores how much of a's content b covers, by commit patch-ids or the
// combined patch-id.
func overlap(a, b *domain.Revision) float64 {
	if a.CombinedPatchID != "" && a.CombinedPatchID == b.CombinedPatchID {
		return 1
	}
	if len(a.PatchIDs) == 0 {
		return 0
	}
	set := map[string]bool{}
	for _, p := range b.PatchIDs {
		set[p] = true
	}
	n := 0
	for _, p := range a.PatchIDs {
		if set[p] {
			n++
		}
	}
	return float64(n) / float64(len(a.PatchIDs))
}

// Containment is how much of a change a ref contains.
type Containment struct {
	Total    int    `json:"total"`
	Found    int    `json:"found"`
	ByFiles  bool   `json:"by_files"`
	Outdated bool   `json:"outdated"`
	Ref      string `json:"ref"`
}

// refIndex is the set of patches reachable from a ref since its base.
type refIndex struct {
	shas  map[string]bool
	pids  map[string]bool
	files map[string]bool
}

func (t *Tracker) indexRef(ctx context.Context, g *gitcache.Repo, tip, base string) (*refIndex, error) {
	commits, err := g.RevList(ctx, tip, base)
	if err != nil {
		return nil, err
	}
	if len(commits) > 5000 {
		commits = commits[len(commits)-5000:]
	}
	infos, err := t.patchIDs(ctx, g, commits)
	if err != nil {
		return nil, err
	}
	idx := &refIndex{shas: map[string]bool{}, pids: map[string]bool{}, files: map[string]bool{}}
	for _, c := range commits {
		idx.shas[c] = true
		ci := infos[c]
		if ci.PatchID != "" {
			idx.pids[ci.PatchID] = true
		}
		for _, f := range ci.FilePatchIDs {
			idx.files[f] = true
		}
	}
	return idx, nil
}

func (t *Tracker) contains(ctx context.Context, g *gitcache.Repo, idx *refIndex, rev *domain.Revision) Containment {
	c := Containment{Total: len(rev.CommitSHAs)}
	for i, sha := range rev.CommitSHAs {
		if idx.shas[sha] || (i < len(rev.PatchIDs) && idx.pids[rev.PatchIDs[i]]) {
			c.Found++
		}
	}
	if c.Found == c.Total || c.Total == 0 {
		return c
	}
	// fall back to per-file patch-ids (squashed or split integration)
	infos, err := t.patchIDs(ctx, g, rev.CommitSHAs)
	if err != nil {
		return c
	}
	allFiles, files := 0, 0
	for _, sha := range rev.CommitSHAs {
		for _, f := range infos[sha].FilePatchIDs {
			allFiles++
			if idx.files[f] {
				files++
			}
		}
	}
	if allFiles > 0 && files == allFiles {
		c.Found, c.ByFiles = c.Total, true
	}
	return c
}

// IntegrationState computes, per change, how much of its current revision
// is in each integration target and in what is deployed (section 7.3).
type IntegrationState struct {
	Integrated map[string]Containment // item id -> containment
	Deployed   map[string]Containment
	Targets    map[string]string // item id -> target id
}

// ComputeIntegration indexes every integration target and deployed SHA.
func (t *Tracker) ComputeIntegration(ctx context.Context, ws string, items []domain.Item) (*IntegrationState, error) {
	st := &IntegrationState{Integrated: map[string]Containment{}, Deployed: map[string]Containment{}, Targets: map[string]string{}}
	if t.Git == nil {
		return st, nil
	}
	targets, err := t.Store.Targets().List(ctx, ws)
	if err != nil {
		return nil, err
	}
	for _, tg := range targets {
		fork, err := t.Store.Repos().Get(ctx, tg.RepoID)
		if err != nil {
			continue
		}
		var upstream *domain.Repo
		if fork.UpstreamRepoID != "" {
			upstream, _ = t.Store.Repos().Get(ctx, fork.UpstreamRepoID)
		}
		g, err := t.Network(ctx, fork)
		if err != nil {
			return nil, err
		}
		tip := refFor(fork, upstream, tg.Branch)
		base := refFor(fork, upstream, tg.BaseRef)
		tipSHA := g.RevParse(ctx, tip)
		if tipSHA == "" || g.RevParse(ctx, base) == "" {
			continue
		}
		if tg.HeadSHA != tipSHA {
			_ = t.Store.Targets().SetHead(ctx, tg.ID, tipSHA)
		}
		idx, err := t.indexRef(ctx, g, tipSHA, base)
		if err != nil {
			return nil, err
		}
		var depIdx *refIndex
		if tg.Environment != "" {
			if d, err := t.Store.Deployments().Latest(ctx, ws, tg.Environment); err == nil && g.HasCommit(ctx, d.SHA) {
				depIdx, _ = t.indexRef(ctx, g, d.SHA, base)
			}
		}
		for _, it := range items {
			if it.Kind != domain.KindChange || it.CurrentRevisionID == "" {
				continue
			}
			rev, err := t.Store.Revisions().Get(ctx, it.CurrentRevisionID)
			if err != nil {
				continue
			}
			c := t.contains(ctx, g, idx, rev)
			c.Ref = tg.Branch
			if c.Found < c.Total {
				// is an older revision integrated? then integration is outdated
				revs, _ := t.Store.Revisions().ListByChange(ctx, it.ID)
				for _, old := range revs {
					if old.ID == rev.ID || old.RebaseOf != "" && old.RebaseOf == rev.RebaseOf {
						continue
					}
					oc := t.contains(ctx, g, idx, &old)
					if oc.Total > 0 && oc.Found == oc.Total {
						c.Outdated = true
						break
					}
				}
			}
			if prev, ok := st.Integrated[it.ID]; !ok || c.Found > prev.Found {
				st.Integrated[it.ID] = c
				st.Targets[it.ID] = tg.ID
			}
			if depIdx != nil {
				dc := t.contains(ctx, g, depIdx, rev)
				dc.Ref = tg.Environment
				st.Deployed[it.ID] = dc
			}
		}
	}
	return st, nil
}

func (t *Tracker) appendEvent(ctx context.Context, ws, itemID, typ string, payload any) {
	b, _ := jsonMarshal(payload)
	_, _ = t.Store.Events().Append(ctx, &domain.Event{WorkspaceID: ws, Source: "tracker", Type: typ, ItemID: itemID, Payload: b})
}

// SortItems orders items for stable output.
func SortItems(items []domain.Item) {
	sort.Slice(items, func(i, j int) bool { return items[i].UpdatedAt.After(items[j].UpdatedAt) })
}

// TargetGit resolves an integration target to its git network and the
// mirror refs of its branch and base.
func (t *Tracker) TargetGit(ctx context.Context, tg *domain.IntegrationTarget) (g *gitcache.Repo, fork *domain.Repo, tipRef, baseRef string, err error) {
	fork, err = t.Store.Repos().Get(ctx, tg.RepoID)
	if err != nil {
		return nil, nil, "", "", err
	}
	var upstream *domain.Repo
	if fork.UpstreamRepoID != "" {
		upstream, _ = t.Store.Repos().Get(ctx, fork.UpstreamRepoID)
	}
	g, err = t.Network(ctx, fork)
	if err != nil {
		return nil, nil, "", "", err
	}
	return g, fork, refFor(fork, upstream, tg.Branch), refFor(fork, upstream, tg.BaseRef), nil
}
