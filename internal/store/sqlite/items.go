package sqlite

import (
	"context"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
)

// ---- items ----

type items struct{ q querier }

const itemCols = `id, workspace_id, kind, title, category, intent, created_by, owner_agent_id, conditions, stage, stage_since, current_revision_id, archived, created_at, updated_at`

func scanItem(s scanner) (*domain.Item, error) {
	var it domain.Item
	var kind, conds, stage string
	var arch int
	var ss, c, u int64
	if err := s.Scan(&it.ID, &it.WorkspaceID, &kind, &it.Title, &it.Category, &it.Intent, &it.CreatedBy, &it.OwnerAgentID, &conds, &stage, &ss, &it.CurrentRevisionID, &arch, &c, &u); err != nil {
		return nil, notFound(err)
	}
	it.Kind = domain.ItemKind(kind)
	it.Stage = domain.Stage(stage)
	it.Conditions = domain.Conditions{}
	unjs(conds, &it.Conditions)
	it.Archived = arch == 1
	it.StageSince, it.CreatedAt, it.UpdatedAt = tm(ss), tm(c), tm(u)
	return &it, nil
}

func (r items) Create(ctx context.Context, it *domain.Item) error {
	now := time.Now().UTC()
	if it.ID == "" {
		it.ID = domain.NewID()
	}
	if it.CreatedAt.IsZero() {
		it.CreatedAt = now
	}
	if it.UpdatedAt.IsZero() {
		it.UpdatedAt = now
	}
	if it.Conditions == nil {
		it.Conditions = domain.Conditions{}
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO items(`+itemCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		it.ID, it.WorkspaceID, string(it.Kind), it.Title, it.Category, it.Intent, it.CreatedBy, it.OwnerAgentID, js(it.Conditions), string(it.Stage), ts(it.StageSince), it.CurrentRevisionID, b2i(it.Archived), ts(it.CreatedAt), ts(it.UpdatedAt))
	return err
}

func (r items) Get(ctx context.Context, id string) (*domain.Item, error) {
	return scanItem(r.q.QueryRowContext(ctx, `SELECT `+itemCols+` FROM items WHERE id = ?`, id))
}

func (r items) Update(ctx context.Context, it *domain.Item) error {
	it.UpdatedAt = time.Now().UTC()
	if it.Conditions == nil {
		it.Conditions = domain.Conditions{}
	}
	return mustAffect(r.q.ExecContext(ctx, `UPDATE items SET kind=?, title=?, category=?, intent=?, owner_agent_id=?, conditions=?, stage=?, stage_since=?, current_revision_id=?, archived=?, updated_at=? WHERE id=?`,
		string(it.Kind), it.Title, it.Category, it.Intent, it.OwnerAgentID, js(it.Conditions), string(it.Stage), ts(it.StageSince), it.CurrentRevisionID, b2i(it.Archived), ts(it.UpdatedAt), it.ID))
}

func (r items) List(ctx context.Context, f store.ItemFilter) ([]domain.Item, error) {
	var where []string
	var args []any
	where = append(where, "i.workspace_id = ?")
	args = append(args, f.WorkspaceID)
	if f.Kind != "" {
		where = append(where, "i.kind = ?")
		args = append(args, string(f.Kind))
	}
	if f.Stage != "" {
		where = append(where, "i.stage = ?")
		args = append(args, string(f.Stage))
	}
	if f.Category != "" {
		where = append(where, "i.category = ?")
		args = append(args, f.Category)
	}
	if f.OwnerAgent != "" {
		where = append(where, "i.owner_agent_id = ?")
		args = append(args, f.OwnerAgent)
	}
	if f.Condition != "" {
		where = append(where, "json_extract(i.conditions, '$.'||?||'.status') = 1")
		args = append(args, f.Condition)
	}
	if f.RepoID != "" {
		where = append(where, "EXISTS (SELECT 1 FROM landings l WHERE l.item_id = i.id AND l.repo_id = ?)")
		args = append(args, f.RepoID)
	}
	if f.Query != "" {
		where = append(where, "(i.title LIKE ? OR i.intent LIKE ? OR i.category LIKE ?)")
		q := "%" + f.Query + "%"
		args = append(args, q, q, q)
	}
	if f.Archived != nil {
		where = append(where, "i.archived = ?")
		args = append(args, b2i(*f.Archived))
	}
	if !f.UpdatedSince.IsZero() {
		where = append(where, "i.updated_at >= ?")
		args = append(args, ts(f.UpdatedSince))
	}
	q := `SELECT ` + prefixed("i.", itemCols) + ` FROM items i WHERE ` + strings.Join(where, " AND ") + ` ORDER BY i.updated_at DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := r.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *it)
	}
	return out, rows.Err()
}

func (r items) Delete(ctx context.Context, id string) error {
	return mustAffect(r.q.ExecContext(ctx, `DELETE FROM items WHERE id = ?`, id))
}

func (r items) Link(ctx context.Context, l *domain.ItemLink) error {
	if l.CreatedAt.IsZero() {
		l.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT OR IGNORE INTO item_links(workspace_id, from_item, to_item, kind, created_at) VALUES (?,?,?,?,?)`,
		l.WorkspaceID, l.FromItem, l.ToItem, string(l.Kind), ts(l.CreatedAt))
	return err
}

func (r items) Unlink(ctx context.Context, from, to string, kind domain.ItemLinkKind) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM item_links WHERE from_item = ? AND to_item = ? AND kind = ?`, from, to, string(kind))
	return err
}

func (r items) Links(ctx context.Context, itemID string) ([]domain.ItemLink, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT workspace_id, from_item, to_item, kind, created_at FROM item_links WHERE from_item = ? OR to_item = ? ORDER BY created_at`, itemID, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ItemLink
	for rows.Next() {
		var l domain.ItemLink
		var k string
		var c int64
		if err := rows.Scan(&l.WorkspaceID, &l.FromItem, &l.ToItem, &k, &c); err != nil {
			return nil, err
		}
		l.Kind = domain.ItemLinkKind(k)
		l.CreatedAt = tm(c)
		out = append(out, l)
	}
	return out, rows.Err()
}

// ---- landings ----

type landings struct{ q querier }

const landingCols = `id, workspace_id, item_id, repo_id, number, kind, side, role, state, title, author, url, head_repo, head_ref, head_sha, base_ref, merge_sha, review_state, ci_state, state_reason, confirmed, link_evidence, forge_created_at, forge_updated_at, forge_closed_at, created_at`

func scanLanding(s scanner) (*domain.Landing, error) {
	var l domain.Landing
	var kind, side, state string
	var conf int
	var fc, fu, fcl, c int64
	if err := s.Scan(&l.ID, &l.WorkspaceID, &l.ItemID, &l.RepoID, &l.Number, &kind, &side, &l.Role, &state, &l.Title, &l.Author, &l.URL,
		&l.HeadRepo, &l.HeadRef, &l.HeadSHA, &l.BaseRef, &l.MergeSHA, &l.ReviewState, &l.CIState, &l.StateReason, &conf, &l.LinkEvidence, &fc, &fu, &fcl, &c); err != nil {
		return nil, notFound(err)
	}
	l.Kind, l.Side, l.State = domain.LandingKind(kind), domain.Side(side), domain.LandingState(state)
	l.Confirmed = conf == 1
	l.ForgeCreated, l.ForgeUpdated, l.ForgeClosedAt, l.CreatedAt = tm(fc), tm(fu), tm(fcl), tm(c)
	return &l, nil
}

func (r landings) Upsert(ctx context.Context, l *domain.Landing) error {
	if l.CreatedAt.IsZero() {
		l.CreatedAt = time.Now().UTC()
	}
	if l.Role == "" {
		l.Role = "whole"
	}
	existing, err := r.GetByNumber(ctx, l.RepoID, l.Number)
	if err == nil {
		l.ID = existing.ID
		l.CreatedAt = existing.CreatedAt
		if l.ItemID == "" {
			l.ItemID = existing.ItemID
		}
		_, err = r.q.ExecContext(ctx, `UPDATE landings SET item_id=?, kind=?, side=?, role=?, state=?, title=?, author=?, url=?, head_repo=?, head_ref=?, head_sha=?, base_ref=?, merge_sha=?, review_state=?, ci_state=?, state_reason=?, confirmed=?, link_evidence=?, forge_created_at=?, forge_updated_at=?, forge_closed_at=? WHERE id=?`,
			l.ItemID, string(l.Kind), string(l.Side), l.Role, string(l.State), l.Title, l.Author, l.URL, l.HeadRepo, l.HeadRef, l.HeadSHA, l.BaseRef, l.MergeSHA, l.ReviewState, l.CIState, l.StateReason, b2i(l.Confirmed), l.LinkEvidence, ts(l.ForgeCreated), ts(l.ForgeUpdated), ts(l.ForgeClosedAt), l.ID)
		return err
	}
	if err != store.ErrNotFound {
		return err
	}
	if l.ID == "" {
		l.ID = domain.NewID()
	}
	_, err = r.q.ExecContext(ctx, `INSERT INTO landings(`+landingCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		l.ID, l.WorkspaceID, l.ItemID, l.RepoID, l.Number, string(l.Kind), string(l.Side), l.Role, string(l.State), l.Title, l.Author, l.URL, l.HeadRepo, l.HeadRef, l.HeadSHA, l.BaseRef, l.MergeSHA, l.ReviewState, l.CIState, l.StateReason, b2i(l.Confirmed), l.LinkEvidence, ts(l.ForgeCreated), ts(l.ForgeUpdated), ts(l.ForgeClosedAt), ts(l.CreatedAt))
	return err
}

func (r landings) Get(ctx context.Context, id string) (*domain.Landing, error) {
	return scanLanding(r.q.QueryRowContext(ctx, `SELECT `+landingCols+` FROM landings WHERE id = ?`, id))
}

func (r landings) GetByNumber(ctx context.Context, repoID string, number int) (*domain.Landing, error) {
	return scanLanding(r.q.QueryRowContext(ctx, `SELECT `+landingCols+` FROM landings WHERE repo_id = ? AND number = ?`, repoID, number))
}

func (r landings) list(ctx context.Context, q string, args ...any) ([]domain.Landing, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+landingCols+` FROM landings WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Landing
	for rows.Next() {
		l, err := scanLanding(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *l)
	}
	return out, rows.Err()
}

func (r landings) ListByItem(ctx context.Context, itemID string) ([]domain.Landing, error) {
	return r.list(ctx, `item_id = ? ORDER BY side, forge_created_at`, itemID)
}

func (r landings) ListByRepo(ctx context.Context, repoID string, openOnly bool) ([]domain.Landing, error) {
	if openOnly {
		return r.list(ctx, `repo_id = ? AND state IN ('open','draft') ORDER BY number`, repoID)
	}
	return r.list(ctx, `repo_id = ? ORDER BY number`, repoID)
}

func (r landings) FindByHead(ctx context.Context, ws, headRepo, headRef string) ([]domain.Landing, error) {
	return r.list(ctx, `workspace_id = ? AND lower(head_repo) = lower(?) AND head_ref = ? ORDER BY forge_created_at`, ws, headRepo, headRef)
}

func (r landings) ListWorkspace(ctx context.Context, ws string) ([]domain.Landing, error) {
	return r.list(ctx, `workspace_id = ? ORDER BY forge_created_at`, ws)
}

func (r landings) Move(ctx context.Context, landingID, itemID string) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE landings SET item_id = ?, confirmed = 1 WHERE id = ?`, itemID, landingID))
}

func (r landings) Delete(ctx context.Context, id string) error {
	return mustAffect(r.q.ExecContext(ctx, `DELETE FROM landings WHERE id = ?`, id))
}

func (r landings) AddHead(ctx context.Context, h *domain.LandingHead) error {
	if h.ObservedAt.IsZero() {
		h.ObservedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT OR IGNORE INTO landing_heads(landing_id, sha, observed_at, cause) VALUES (?,?,?,?)`, h.LandingID, h.SHA, ts(h.ObservedAt), h.Cause)
	return err
}

func (r landings) Heads(ctx context.Context, landingID string) ([]domain.LandingHead, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT landing_id, sha, observed_at, cause FROM landing_heads WHERE landing_id = ? ORDER BY observed_at`, landingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.LandingHead
	for rows.Next() {
		var h domain.LandingHead
		var o int64
		if err := rows.Scan(&h.LandingID, &h.SHA, &o, &h.Cause); err != nil {
			return nil, err
		}
		h.ObservedAt = tm(o)
		out = append(out, h)
	}
	return out, rows.Err()
}

// ---- revisions ----

type revisions struct{ q querier }

const revCols = `id, workspace_id, change_id, seq, landing_id, head_sha, base_sha, commit_shas, patch_ids, combined_patch_id, rebase_of, created_at`

func scanRevision(s scanner) (*domain.Revision, error) {
	var r domain.Revision
	var shas, pids string
	var c int64
	if err := s.Scan(&r.ID, &r.WorkspaceID, &r.ChangeID, &r.Seq, &r.LandingID, &r.HeadSHA, &r.BaseSHA, &shas, &pids, &r.CombinedPatchID, &r.RebaseOf, &c); err != nil {
		return nil, notFound(err)
	}
	unjs(shas, &r.CommitSHAs)
	unjs(pids, &r.PatchIDs)
	r.CreatedAt = tm(c)
	return &r, nil
}

func (r revisions) Create(ctx context.Context, x *domain.Revision) error {
	if x.ID == "" {
		x.ID = domain.NewID()
	}
	if x.CreatedAt.IsZero() {
		x.CreatedAt = time.Now().UTC()
	}
	if x.Seq == 0 {
		var max int
		_ = r.q.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM revisions WHERE change_id = ?`, x.ChangeID).Scan(&max)
		x.Seq = max + 1
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO revisions(`+revCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.ID, x.WorkspaceID, x.ChangeID, x.Seq, x.LandingID, x.HeadSHA, x.BaseSHA, js(x.CommitSHAs), js(x.PatchIDs), x.CombinedPatchID, x.RebaseOf, ts(x.CreatedAt))
	return err
}

func (r revisions) Get(ctx context.Context, id string) (*domain.Revision, error) {
	return scanRevision(r.q.QueryRowContext(ctx, `SELECT `+revCols+` FROM revisions WHERE id = ?`, id))
}

func (r revisions) ListByChange(ctx context.Context, changeID string) ([]domain.Revision, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+revCols+` FROM revisions WHERE change_id = ? ORDER BY seq`, changeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Revision
	for rows.Next() {
		x, err := scanRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *x)
	}
	return out, rows.Err()
}

func (r revisions) Latest(ctx context.Context, changeID string) (*domain.Revision, error) {
	return scanRevision(r.q.QueryRowContext(ctx, `SELECT `+revCols+` FROM revisions WHERE change_id = ? ORDER BY seq DESC LIMIT 1`, changeID))
}

func (r revisions) FindByHead(ctx context.Context, changeID, sha string) (*domain.Revision, error) {
	return scanRevision(r.q.QueryRowContext(ctx, `SELECT `+revCols+` FROM revisions WHERE change_id = ? AND head_sha = ? ORDER BY seq DESC LIMIT 1`, changeID, sha))
}

// ---- commit index ----

type commits struct{ q querier }

func (r commits) Put(ctx context.Context, c *domain.CommitInfo) error {
	_, err := r.q.ExecContext(ctx, `INSERT INTO commit_index(network, sha, patch_id, file_patch_ids, subject, authored_at) VALUES (?,?,?,?,?,?)
		ON CONFLICT(network, sha) DO UPDATE SET patch_id=excluded.patch_id, file_patch_ids=excluded.file_patch_ids, subject=excluded.subject, authored_at=excluded.authored_at`,
		c.Network, c.SHA, c.PatchID, js(c.FilePatchIDs), c.Subject, ts(c.AuthoredAt))
	return err
}

func scanCommit(s scanner) (*domain.CommitInfo, error) {
	var c domain.CommitInfo
	var f string
	var a int64
	if err := s.Scan(&c.Network, &c.SHA, &c.PatchID, &f, &c.Subject, &a); err != nil {
		return nil, notFound(err)
	}
	unjs(f, &c.FilePatchIDs)
	c.AuthoredAt = tm(a)
	return &c, nil
}

func (r commits) Get(ctx context.Context, network, sha string) (*domain.CommitInfo, error) {
	return scanCommit(r.q.QueryRowContext(ctx, `SELECT network, sha, patch_id, file_patch_ids, subject, authored_at FROM commit_index WHERE network = ? AND sha = ?`, network, sha))
}

func (r commits) FindByPatchID(ctx context.Context, network, pid string) ([]domain.CommitInfo, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT network, sha, patch_id, file_patch_ids, subject, authored_at FROM commit_index WHERE network = ? AND patch_id = ?`, network, pid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.CommitInfo
	for rows.Next() {
		c, err := scanCommit(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// ---- feedback ----

type feedback struct{ q querier }

const fbCols = `id, workspace_id, item_id, landing_id, source_kind, source_id, author, body, url, path, line, state, addressed_in_revision, created_at, updated_at`

func scanFeedback(s scanner) (*domain.Feedback, error) {
	var f domain.Feedback
	var st string
	var c, u int64
	if err := s.Scan(&f.ID, &f.WorkspaceID, &f.ItemID, &f.LandingID, &f.SourceKind, &f.SourceID, &f.Author, &f.Body, &f.URL, &f.Path, &f.Line, &st, &f.AddressedInRevision, &c, &u); err != nil {
		return nil, notFound(err)
	}
	f.State = domain.FeedbackState(st)
	f.CreatedAt, f.UpdatedAt = tm(c), tm(u)
	return &f, nil
}

func (r feedback) Upsert(ctx context.Context, f *domain.Feedback) (bool, error) {
	now := time.Now().UTC()
	if f.CreatedAt.IsZero() {
		f.CreatedAt = now
	}
	f.UpdatedAt = now
	var id, st string
	err := r.q.QueryRowContext(ctx, `SELECT id, state FROM feedback_items WHERE workspace_id = ? AND source_kind = ? AND source_id = ?`, f.WorkspaceID, f.SourceKind, f.SourceID).Scan(&id, &st)
	if err == nil {
		f.ID = id
		f.State = domain.FeedbackState(st) // state is owned by agents/humans after creation
		_, err = r.q.ExecContext(ctx, `UPDATE feedback_items SET item_id=?, landing_id=?, author=?, body=?, url=?, path=?, line=?, updated_at=? WHERE id=?`,
			f.ItemID, f.LandingID, f.Author, f.Body, f.URL, f.Path, f.Line, ts(f.UpdatedAt), f.ID)
		return false, err
	}
	if notFound(err) != store.ErrNotFound {
		return false, err
	}
	if f.ID == "" {
		f.ID = domain.NewID()
	}
	if f.State == "" {
		f.State = domain.FeedbackOpen
	}
	_, err = r.q.ExecContext(ctx, `INSERT INTO feedback_items(`+fbCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.ID, f.WorkspaceID, f.ItemID, f.LandingID, f.SourceKind, f.SourceID, f.Author, f.Body, f.URL, f.Path, f.Line, string(f.State), f.AddressedInRevision, ts(f.CreatedAt), ts(f.UpdatedAt))
	return err == nil, err
}

func (r feedback) Get(ctx context.Context, id string) (*domain.Feedback, error) {
	return scanFeedback(r.q.QueryRowContext(ctx, `SELECT `+fbCols+` FROM feedback_items WHERE id = ?`, id))
}

func (r feedback) list(ctx context.Context, q string, args ...any) ([]domain.Feedback, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+fbCols+` FROM feedback_items WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Feedback
	for rows.Next() {
		f, err := scanFeedback(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *f)
	}
	return out, rows.Err()
}

func (r feedback) ListByItem(ctx context.Context, itemID string, openOnly bool) ([]domain.Feedback, error) {
	if openOnly {
		return r.list(ctx, `item_id = ? AND state IN ('open','needs_human') ORDER BY created_at`, itemID)
	}
	return r.list(ctx, `item_id = ? ORDER BY created_at`, itemID)
}

func (r feedback) ListOpen(ctx context.Context, ws string) ([]domain.Feedback, error) {
	return r.list(ctx, `workspace_id = ? AND state IN ('open','needs_human') ORDER BY created_at`, ws)
}

func (r feedback) SetState(ctx context.Context, id string, st domain.FeedbackState, rev string) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE feedback_items SET state = ?, addressed_in_revision = ?, updated_at = ? WHERE id = ?`, string(st), rev, ts(time.Now().UTC()), id))
}
