package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
)

// ---- actions ----

type actions struct{ q querier }

const actionCols = `id, workspace_id, item_id, kind, tier, payload, content_hash, status, requested_by, approval_id, note, result_url, error, created_at, updated_at`

func scanAction(s scanner) (*domain.Action, error) {
	var a domain.Action
	var tier, st, payload string
	var c, u int64
	if err := s.Scan(&a.ID, &a.WorkspaceID, &a.ItemID, &a.Kind, &tier, &payload, &a.ContentHash, &st, &a.RequestedBy, &a.ApprovalID, &a.Note, &a.ResultURL, &a.Error, &c, &u); err != nil {
		return nil, notFound(err)
	}
	a.Tier, a.Status = domain.Tier(tier), domain.ActionStatus(st)
	a.Payload = []byte(payload)
	a.CreatedAt, a.UpdatedAt = tm(c), tm(u)
	return &a, nil
}

func (r actions) Create(ctx context.Context, a *domain.Action) error {
	now := time.Now().UTC()
	if a.ID == "" {
		a.ID = domain.NewID()
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	a.UpdatedAt = now
	_, err := r.q.ExecContext(ctx, `INSERT INTO actions(`+actionCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.WorkspaceID, a.ItemID, a.Kind, string(a.Tier), string(a.Payload), a.ContentHash, string(a.Status), a.RequestedBy, a.ApprovalID, a.Note, a.ResultURL, a.Error, ts(a.CreatedAt), ts(a.UpdatedAt))
	return err
}

func (r actions) Get(ctx context.Context, id string) (*domain.Action, error) {
	return scanAction(r.q.QueryRowContext(ctx, `SELECT `+actionCols+` FROM actions WHERE id = ?`, id))
}

func (r actions) Update(ctx context.Context, a *domain.Action) error {
	a.UpdatedAt = time.Now().UTC()
	return mustAffect(r.q.ExecContext(ctx, `UPDATE actions SET item_id=?, kind=?, tier=?, payload=?, content_hash=?, status=?, approval_id=?, note=?, result_url=?, error=?, updated_at=? WHERE id=?`,
		a.ItemID, a.Kind, string(a.Tier), string(a.Payload), a.ContentHash, string(a.Status), a.ApprovalID, a.Note, a.ResultURL, a.Error, ts(a.UpdatedAt), a.ID))
}

func (r actions) List(ctx context.Context, f store.ActionFilter) ([]domain.Action, error) {
	where := []string{"workspace_id = ?"}
	args := []any{f.WorkspaceID}
	if f.ItemID != "" {
		where = append(where, "item_id = ?")
		args = append(args, f.ItemID)
	}
	if f.Tier != "" {
		where = append(where, "tier = ?")
		args = append(args, string(f.Tier))
	}
	if len(f.Status) > 0 {
		where = append(where, "status IN ("+placeholders(len(f.Status))+")")
		for _, s := range f.Status {
			args = append(args, string(s))
		}
	}
	q := `SELECT ` + actionCols + ` FROM actions WHERE ` + strings.Join(where, " AND ") + ` ORDER BY created_at DESC`
	if f.Limit > 0 {
		q += ` LIMIT ?`
		args = append(args, f.Limit)
	}
	rows, err := r.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Action
	for rows.Next() {
		a, err := scanAction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (r actions) Transition(ctx context.Context, id string, from, to domain.ActionStatus) error {
	res, err := r.q.ExecContext(ctx, `UPDATE actions SET status = ?, updated_at = ? WHERE id = ? AND status = ?`, string(to), ts(time.Now().UTC()), id, string(from))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return store.ErrConflict
	}
	return nil
}

// ---- approvals ----

type approvals struct{ q querier }

const approvalCols = `id, workspace_id, user_id, device, decision, action_ids, hashes, decided_at, expires_at`

func scanApproval(s scanner) (*domain.Approval, error) {
	var a domain.Approval
	var ids, hashes string
	var d, e int64
	if err := s.Scan(&a.ID, &a.WorkspaceID, &a.UserID, &a.Device, &a.Decision, &ids, &hashes, &d, &e); err != nil {
		return nil, notFound(err)
	}
	unjs(ids, &a.ActionIDs)
	unjs(hashes, &a.Hashes)
	a.DecidedAt, a.ExpiresAt = tm(d), tm(e)
	return &a, nil
}

func (r approvals) Create(ctx context.Context, a *domain.Approval) error {
	if a.ID == "" {
		a.ID = domain.NewID()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO approvals(`+approvalCols+`) VALUES (?,?,?,?,?,?,?,?,?)`,
		a.ID, a.WorkspaceID, a.UserID, a.Device, a.Decision, js(a.ActionIDs), js(a.Hashes), ts(a.DecidedAt), ts(a.ExpiresAt))
	return err
}

func (r approvals) Get(ctx context.Context, id string) (*domain.Approval, error) {
	return scanApproval(r.q.QueryRowContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE id = ?`, id))
}

func (r approvals) List(ctx context.Context, ws string, limit int) ([]domain.Approval, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := r.q.QueryContext(ctx, `SELECT `+approvalCols+` FROM approvals WHERE workspace_id = ? ORDER BY decided_at DESC LIMIT ?`, ws, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (r approvals) ExtendExpiry(ctx context.Context, ws string, notBefore, newExpiry time.Time) error {
	_, err := r.q.ExecContext(ctx, `UPDATE approvals SET expires_at = ? WHERE workspace_id = ? AND decision = 'approve' AND expires_at >= ? AND expires_at < ?`,
		ts(newExpiry), ws, ts(notBefore), ts(newExpiry))
	return err
}

// ---- agents ----

type agents struct{ q querier }

const agentCols = `id, workspace_id, name, client_kind, delivery, routine_id, routine_token, schedule, created_at, last_seen_at`

func scanAgent(s scanner) (*domain.Agent, error) {
	var a domain.Agent
	var ck, sched string
	var c, l int64
	if err := s.Scan(&a.ID, &a.WorkspaceID, &a.Name, &ck, &a.Delivery, &a.RoutineID, &a.RoutineTokenCipher, &sched, &c, &l); err != nil {
		return nil, notFound(err)
	}
	a.ClientKind = domain.ClientKind(ck)
	a.HasRoutineToken = len(a.RoutineTokenCipher) > 0
	if sched != "" {
		var s domain.Schedule
		unjs(sched, &s)
		a.Schedule = &s
	}
	a.CreatedAt, a.LastSeenAt = tm(c), tm(l)
	return &a, nil
}

func schedJSON(s *domain.Schedule) string {
	if s == nil {
		return ""
	}
	return js(s)
}

func (r agents) Create(ctx context.Context, a *domain.Agent) error {
	if a.ID == "" {
		a.ID = domain.NewID()
	}
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now().UTC()
	}
	if a.Delivery == "" {
		a.Delivery = "none"
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO agents(`+agentCols+`) VALUES (?,?,?,?,?,?,?,?,?,?)`,
		a.ID, a.WorkspaceID, a.Name, string(a.ClientKind), a.Delivery, a.RoutineID, a.RoutineTokenCipher, schedJSON(a.Schedule), ts(a.CreatedAt), ts(a.LastSeenAt))
	return err
}

func (r agents) Get(ctx context.Context, id string) (*domain.Agent, error) {
	return scanAgent(r.q.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agents WHERE id = ?`, id))
}

func (r agents) List(ctx context.Context, ws string) ([]domain.Agent, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+agentCols+` FROM agents WHERE workspace_id = ? ORDER BY name`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Agent
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (r agents) Update(ctx context.Context, a *domain.Agent) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE agents SET name=?, client_kind=?, delivery=?, routine_id=?, routine_token=?, schedule=? WHERE id=?`,
		a.Name, string(a.ClientKind), a.Delivery, a.RoutineID, a.RoutineTokenCipher, schedJSON(a.Schedule), a.ID))
}

func (r agents) Delete(ctx context.Context, id string) error {
	return mustAffect(r.q.ExecContext(ctx, `DELETE FROM agents WHERE id = ?`, id))
}

func (r agents) Touch(ctx context.Context, id string, at time.Time) error {
	_, err := r.q.ExecContext(ctx, `UPDATE agents SET last_seen_at = ? WHERE id = ?`, ts(at), id)
	return err
}

// ---- tokens ----

type tokens struct{ q querier }

const tokenCols = `id, workspace_id, agent_id, name, kind, hash, scopes, item_filter, client_id, expires_at, last_used_at, revoked_at, created_at`

func scanToken(s scanner) (*domain.Token, error) {
	var t domain.Token
	var scopes, filter string
	var e, l, rv, c int64
	if err := s.Scan(&t.ID, &t.WorkspaceID, &t.AgentID, &t.Name, &t.Kind, &t.Hash, &scopes, &filter, &t.ClientID, &e, &l, &rv, &c); err != nil {
		return nil, notFound(err)
	}
	unjs(scopes, &t.Scopes)
	unjs(filter, &t.ItemFilter)
	t.ExpiresAt, t.LastUsedAt, t.RevokedAt, t.CreatedAt = tm(e), tm(l), tm(rv), tm(c)
	return &t, nil
}

func (r tokens) Create(ctx context.Context, t *domain.Token) error {
	if t.ID == "" {
		t.ID = domain.NewID()
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO tokens(`+tokenCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.WorkspaceID, t.AgentID, t.Name, t.Kind, t.Hash, js(t.Scopes), js(t.ItemFilter), t.ClientID, ts(t.ExpiresAt), ts(t.LastUsedAt), ts(t.RevokedAt), ts(t.CreatedAt))
	if isUnique(err) {
		return store.ErrConflict
	}
	return err
}

func (r tokens) GetByHash(ctx context.Context, hash string) (*domain.Token, error) {
	return scanToken(r.q.QueryRowContext(ctx, `SELECT `+tokenCols+` FROM tokens WHERE hash = ?`, hash))
}

func (r tokens) ListByAgent(ctx context.Context, agentID string) ([]domain.Token, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+tokenCols+` FROM tokens WHERE agent_id = ? AND kind != 'oauth_refresh' ORDER BY created_at DESC`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Token
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

func (r tokens) Revoke(ctx context.Context, id string, at time.Time) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE tokens SET revoked_at = ? WHERE id = ?`, ts(at), id))
}

func (r tokens) Touch(ctx context.Context, id string, at time.Time) error {
	_, err := r.q.ExecContext(ctx, `UPDATE tokens SET last_used_at = ? WHERE id = ?`, ts(at), id)
	return err
}

// ---- work items ----

type work struct{ q querier }

const workCols = `id, workspace_id, agent_id, item_id, reason, details, urgent, status, ready_at, delivered_via, delivered_at, session_url, created_at, updated_at`

func scanWork(s scanner) (*domain.WorkItem, error) {
	var w domain.WorkItem
	var details, st string
	var urgent int
	var ra, da, c, u int64
	if err := s.Scan(&w.ID, &w.WorkspaceID, &w.AgentID, &w.ItemID, &w.Reason, &details, &urgent, &st, &ra, &w.DeliveredVia, &da, &w.SessionURL, &c, &u); err != nil {
		return nil, notFound(err)
	}
	unjs(details, &w.Details)
	w.Urgent = urgent == 1
	w.Status = domain.WorkStatus(st)
	w.ReadyAt, w.DeliveredAt, w.CreatedAt, w.UpdatedAt = tm(ra), tm(da), tm(c), tm(u)
	return &w, nil
}

func (r work) Enqueue(ctx context.Context, w *domain.WorkItem) (*domain.WorkItem, error) {
	now := time.Now().UTC()
	if w.ItemID != "" {
		existing, err := scanWork(r.q.QueryRowContext(ctx, `SELECT `+workCols+` FROM work_items WHERE agent_id = ? AND item_id = ? AND status = 'queued' ORDER BY created_at DESC LIMIT 1`, w.AgentID, w.ItemID))
		if err == nil {
			// coalesce: merge details, keep the later ready time unless urgent
			seen := map[string]bool{}
			for _, d := range existing.Details {
				seen[d] = true
			}
			for _, d := range w.Details {
				if !seen[d] {
					existing.Details = append(existing.Details, d)
					seen[d] = true
				}
			}
			if w.Reason != existing.Reason && !strings.Contains(existing.Reason, w.Reason) {
				existing.Reason += ", " + w.Reason
			}
			existing.Urgent = existing.Urgent || w.Urgent
			if w.ReadyAt.After(existing.ReadyAt) {
				existing.ReadyAt = w.ReadyAt
			}
			if existing.Urgent && w.Urgent {
				existing.ReadyAt = w.ReadyAt
			}
			existing.DeliveredVia, existing.DeliveredAt = "", time.Time{}
			existing.UpdatedAt = now
			_, err = r.q.ExecContext(ctx, `UPDATE work_items SET reason=?, details=?, urgent=?, ready_at=?, delivered_via='', delivered_at=0, updated_at=? WHERE id=?`,
				existing.Reason, js(existing.Details), b2i(existing.Urgent), ts(existing.ReadyAt), ts(now), existing.ID)
			return existing, err
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	if w.ID == "" {
		w.ID = domain.NewID()
	}
	if w.Status == "" {
		w.Status = domain.WorkQueued
	}
	if w.ReadyAt.IsZero() {
		w.ReadyAt = now
	}
	if w.Details == nil {
		w.Details = []string{}
	}
	w.CreatedAt, w.UpdatedAt = now, now
	_, err := r.q.ExecContext(ctx, `INSERT INTO work_items(`+workCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		w.ID, w.WorkspaceID, w.AgentID, w.ItemID, w.Reason, js(w.Details), b2i(w.Urgent), string(w.Status), ts(w.ReadyAt), w.DeliveredVia, ts(w.DeliveredAt), w.SessionURL, ts(w.CreatedAt), ts(w.UpdatedAt))
	return w, err
}

func (r work) Get(ctx context.Context, id string) (*domain.WorkItem, error) {
	return scanWork(r.q.QueryRowContext(ctx, `SELECT `+workCols+` FROM work_items WHERE id = ?`, id))
}

func (r work) list(ctx context.Context, q string, args ...any) ([]domain.WorkItem, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+workCols+` FROM work_items WHERE `+q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.WorkItem
	for rows.Next() {
		w, err := scanWork(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *w)
	}
	return out, rows.Err()
}

func (r work) Ready(ctx context.Context, agentID string, now time.Time, urgentOnly bool, limit int) ([]domain.WorkItem, error) {
	if limit <= 0 {
		limit = 20
	}
	q := `agent_id = ? AND status = 'queued' AND ready_at <= ?`
	if urgentOnly {
		q += ` AND urgent = 1`
	}
	return r.list(ctx, q+` ORDER BY urgent DESC, ready_at LIMIT ?`, agentID, ts(now), limit)
}

func (r work) List(ctx context.Context, ws string, status []domain.WorkStatus, limit int) ([]domain.WorkItem, error) {
	if limit <= 0 {
		limit = 200
	}
	args := []any{ws}
	q := `workspace_id = ?`
	if len(status) > 0 {
		q += ` AND status IN (` + placeholders(len(status)) + `)`
		for _, s := range status {
			args = append(args, string(s))
		}
	}
	args = append(args, limit)
	return r.list(ctx, q+` ORDER BY updated_at DESC LIMIT ?`, args...)
}

func (r work) SetStatus(ctx context.Context, id string, st domain.WorkStatus) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE work_items SET status = ?, updated_at = ? WHERE id = ?`, string(st), ts(time.Now().UTC()), id))
}

func (r work) Requeue(ctx context.Context, id string, readyAt time.Time) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE work_items SET status = 'queued', ready_at = ?, delivered_via = '', delivered_at = 0, updated_at = ? WHERE id = ?`, ts(readyAt), ts(time.Now().UTC()), id))
}

func (r work) MarkDelivered(ctx context.Context, id, via, url string, at time.Time) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE work_items SET delivered_via = ?, delivered_at = ?, session_url = CASE WHEN ? = '' THEN session_url ELSE ? END, updated_at = ? WHERE id = ?`,
		via, ts(at), url, url, ts(at), id))
}

func (r work) PendingPush(ctx context.Context, now time.Time) ([]domain.WorkItem, error) {
	return r.list(ctx, `status = 'queued' AND ready_at <= ? AND delivered_at = 0 ORDER BY ready_at LIMIT 100`, ts(now))
}

// ---- sessions and leases ----

type sessions struct{ q querier }

func (r sessions) Upsert(ctx context.Context, s *domain.Session) error {
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	if s.LastSeen.IsZero() {
		s.LastSeen = now
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO sessions(id, workspace_id, agent_id, kind, external_url, last_seen, created_at) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET last_seen = excluded.last_seen, external_url = CASE WHEN excluded.external_url = '' THEN sessions.external_url ELSE excluded.external_url END`,
		s.ID, s.WorkspaceID, s.AgentID, s.Kind, s.ExternalURL, ts(s.LastSeen), ts(s.CreatedAt))
	return err
}

func (r sessions) ListByAgent(ctx context.Context, agentID string) ([]domain.Session, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT id, workspace_id, agent_id, kind, external_url, last_seen, created_at FROM sessions WHERE agent_id = ? ORDER BY last_seen DESC LIMIT 50`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Session
	for rows.Next() {
		var s domain.Session
		var l, c int64
		if err := rows.Scan(&s.ID, &s.WorkspaceID, &s.AgentID, &s.Kind, &s.ExternalURL, &l, &c); err != nil {
			return nil, err
		}
		s.LastSeen, s.CreatedAt = tm(l), tm(c)
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r sessions) Claim(ctx context.Context, l *domain.Lease, now time.Time) error {
	cur, err := r.Lease(ctx, l.ItemID, now)
	if err == nil && cur.AgentID != l.AgentID {
		return store.ErrConflict
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	_, err = r.q.ExecContext(ctx, `INSERT INTO leases(item_id, workspace_id, agent_id, session_id, expires_at) VALUES (?,?,?,?,?)
		ON CONFLICT(item_id) DO UPDATE SET agent_id = excluded.agent_id, session_id = excluded.session_id, expires_at = excluded.expires_at`,
		l.ItemID, l.WorkspaceID, l.AgentID, l.SessionID, ts(l.ExpiresAt))
	return err
}

func (r sessions) Release(ctx context.Context, itemID, agentID string) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM leases WHERE item_id = ? AND agent_id = ?`, itemID, agentID)
	return err
}

func (r sessions) Lease(ctx context.Context, itemID string, now time.Time) (*domain.Lease, error) {
	var l domain.Lease
	var e int64
	err := r.q.QueryRowContext(ctx, `SELECT item_id, workspace_id, agent_id, session_id, expires_at FROM leases WHERE item_id = ? AND expires_at > ?`, itemID, ts(now)).
		Scan(&l.ItemID, &l.WorkspaceID, &l.AgentID, &l.SessionID, &e)
	if err != nil {
		return nil, notFound(err)
	}
	l.ExpiresAt = tm(e)
	return &l, nil
}

// ---- notes ----

type notes struct{ q querier }

func (r notes) Create(ctx context.Context, n *domain.Note) error {
	if n.ID == "" {
		n.ID = domain.NewID()
	}
	if n.CreatedAt.IsZero() {
		n.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO notes(id, workspace_id, item_id, author, kind, body, created_at) VALUES (?,?,?,?,?,?,?)`,
		n.ID, n.WorkspaceID, n.ItemID, n.Author, n.Kind, n.Body, ts(n.CreatedAt))
	return err
}

func (r notes) ListByItem(ctx context.Context, itemID string) ([]domain.Note, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT id, workspace_id, item_id, author, kind, body, created_at FROM notes WHERE item_id = ? ORDER BY created_at`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Note
	for rows.Next() {
		var n domain.Note
		var c int64
		if err := rows.Scan(&n.ID, &n.WorkspaceID, &n.ItemID, &n.Author, &n.Kind, &n.Body, &c); err != nil {
			return nil, err
		}
		n.CreatedAt = tm(c)
		out = append(out, n)
	}
	return out, rows.Err()
}

// ---- deployments ----

type deployments struct{ q querier }

func (r deployments) Create(ctx context.Context, d *domain.Deployment) error {
	if d.ID == "" {
		d.ID = domain.NewID()
	}
	if d.ObservedAt.IsZero() {
		d.ObservedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO deployments(id, workspace_id, target_id, environment, sha, source, observed_at) VALUES (?,?,?,?,?,?,?)`,
		d.ID, d.WorkspaceID, d.TargetID, d.Environment, d.SHA, d.Source, ts(d.ObservedAt))
	return err
}

func scanDeployment(s scanner) (*domain.Deployment, error) {
	var d domain.Deployment
	var o int64
	if err := s.Scan(&d.ID, &d.WorkspaceID, &d.TargetID, &d.Environment, &d.SHA, &d.Source, &o); err != nil {
		return nil, notFound(err)
	}
	d.ObservedAt = tm(o)
	return &d, nil
}

func (r deployments) Latest(ctx context.Context, ws, env string) (*domain.Deployment, error) {
	return scanDeployment(r.q.QueryRowContext(ctx, `SELECT id, workspace_id, target_id, environment, sha, source, observed_at FROM deployments WHERE workspace_id = ? AND environment = ? ORDER BY observed_at DESC LIMIT 1`, ws, env))
}

func (r deployments) List(ctx context.Context, ws string, limit int) ([]domain.Deployment, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := r.q.QueryContext(ctx, `SELECT id, workspace_id, target_id, environment, sha, source, observed_at FROM deployments WHERE workspace_id = ? ORDER BY observed_at DESC LIMIT ?`, ws, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Deployment
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// ---- builds ----

type builds struct{ q querier }

const buildCols = `id, workspace_id, target_id, seq, base_sha, result_sha, included, skipped, status, log, created_at, promoted_at`

func scanBuild(s scanner) (*domain.Build, error) {
	var b domain.Build
	var inc, skip string
	var c, p int64
	if err := s.Scan(&b.ID, &b.WorkspaceID, &b.TargetID, &b.Seq, &b.BaseSHA, &b.ResultSHA, &inc, &skip, &b.Status, &b.Log, &c, &p); err != nil {
		return nil, notFound(err)
	}
	unjs(inc, &b.Included)
	unjs(skip, &b.Skipped)
	b.CreatedAt, b.PromotedAt = tm(c), tm(p)
	return &b, nil
}

func (r builds) Create(ctx context.Context, b *domain.Build) error {
	if b.ID == "" {
		b.ID = domain.NewID()
	}
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO builds(`+buildCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		b.ID, b.WorkspaceID, b.TargetID, b.Seq, b.BaseSHA, b.ResultSHA, js(b.Included), js(b.Skipped), b.Status, b.Log, ts(b.CreatedAt), ts(b.PromotedAt))
	return err
}

func (r builds) Get(ctx context.Context, id string) (*domain.Build, error) {
	return scanBuild(r.q.QueryRowContext(ctx, `SELECT `+buildCols+` FROM builds WHERE id = ?`, id))
}

func (r builds) Update(ctx context.Context, b *domain.Build) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE builds SET base_sha=?, result_sha=?, included=?, skipped=?, status=?, log=?, promoted_at=? WHERE id=?`,
		b.BaseSHA, b.ResultSHA, js(b.Included), js(b.Skipped), b.Status, b.Log, ts(b.PromotedAt), b.ID))
}

func (r builds) ListByTarget(ctx context.Context, targetID string, limit int) ([]domain.Build, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := r.q.QueryContext(ctx, `SELECT `+buildCols+` FROM builds WHERE target_id = ? ORDER BY seq DESC LIMIT ?`, targetID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Build
	for rows.Next() {
		b, err := scanBuild(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

func (r builds) NextSeq(ctx context.Context, targetID string) (int, error) {
	var max int
	err := r.q.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq),0) FROM builds WHERE target_id = ?`, targetID).Scan(&max)
	return max + 1, err
}

func (r builds) FindBySHA(ctx context.Context, ws, sha string) (*domain.Build, error) {
	return scanBuild(r.q.QueryRowContext(ctx, `SELECT `+buildCols+` FROM builds WHERE workspace_id = ? AND result_sha = ? ORDER BY seq DESC LIMIT 1`, ws, sha))
}

// ---- events ----

type events struct{ q querier }

func (r events) Append(ctx context.Context, e *domain.Event) (bool, error) {
	if e.ReceivedAt.IsZero() {
		e.ReceivedAt = time.Now().UTC()
	}
	if len(e.Payload) == 0 {
		e.Payload = []byte("{}")
	}
	var dedup any
	if e.DedupKey != "" {
		dedup = e.DedupKey
	}
	res, err := r.q.ExecContext(ctx, `INSERT INTO events(workspace_id, source, type, item_id, dedup_key, payload, received_at) VALUES (?,?,?,?,?,?,?)`,
		e.WorkspaceID, e.Source, e.Type, e.ItemID, dedup, string(e.Payload), ts(e.ReceivedAt))
	if isUnique(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	e.Seq, _ = res.LastInsertId()
	return true, nil
}

func (r events) List(ctx context.Context, f store.EventFilter) ([]domain.Event, error) {
	where := []string{"workspace_id = ?", "seq > ?"}
	args := []any{f.WorkspaceID, f.AfterSeq}
	if f.ItemID != "" {
		where = append(where, "item_id = ?")
		args = append(args, f.ItemID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 200
	}
	args = append(args, limit)
	order := "DESC"
	if f.AfterSeq > 0 {
		order = "ASC"
	}
	rows, err := r.q.QueryContext(ctx, `SELECT seq, workspace_id, source, type, item_id, payload, received_at FROM events WHERE `+strings.Join(where, " AND ")+` ORDER BY seq `+order+` LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Event
	for rows.Next() {
		var e domain.Event
		var p string
		var rcv int64
		if err := rows.Scan(&e.Seq, &e.WorkspaceID, &e.Source, &e.Type, &e.ItemID, &p, &rcv); err != nil {
			return nil, err
		}
		e.Payload = []byte(p)
		e.ReceivedAt = tm(rcv)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- pauses ----

type pauses struct{ q querier }

const pauseCols = `id, workspace_id, start_at, end_at, note, daily_digest, agents_keep_going, away_notice, away_template, away_template_hash, away_approved_by, created_at`

func scanPause(s scanner) (*domain.Pause, error) {
	var p domain.Pause
	var st, en, c int64
	var dd, akg, an int
	if err := s.Scan(&p.ID, &p.WorkspaceID, &st, &en, &p.Note, &dd, &akg, &an, &p.AwayTemplate, &p.AwayTemplateHash, &p.AwayApprovedBy, &c); err != nil {
		return nil, notFound(err)
	}
	p.Start, p.End, p.CreatedAt = tm(st), tm(en), tm(c)
	p.DailyDigest, p.AgentsKeepGoing, p.AwayNotice = dd == 1, akg == 1, an == 1
	return &p, nil
}

func (r pauses) Create(ctx context.Context, p *domain.Pause) error {
	if p.ID == "" {
		p.ID = domain.NewID()
	}
	if p.CreatedAt.IsZero() {
		p.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO pauses(`+pauseCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.ID, p.WorkspaceID, ts(p.Start), ts(p.End), p.Note, b2i(p.DailyDigest), b2i(p.AgentsKeepGoing), b2i(p.AwayNotice), p.AwayTemplate, p.AwayTemplateHash, p.AwayApprovedBy, ts(p.CreatedAt))
	return err
}

func (r pauses) Update(ctx context.Context, p *domain.Pause) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE pauses SET start_at=?, end_at=?, note=?, daily_digest=?, agents_keep_going=?, away_notice=?, away_template=?, away_template_hash=?, away_approved_by=? WHERE id=?`,
		ts(p.Start), ts(p.End), p.Note, b2i(p.DailyDigest), b2i(p.AgentsKeepGoing), b2i(p.AwayNotice), p.AwayTemplate, p.AwayTemplateHash, p.AwayApprovedBy, p.ID))
}

func (r pauses) Delete(ctx context.Context, id string) error {
	return mustAffect(r.q.ExecContext(ctx, `DELETE FROM pauses WHERE id = ?`, id))
}

func (r pauses) List(ctx context.Context, ws string) ([]domain.Pause, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+pauseCols+` FROM pauses WHERE workspace_id = ? ORDER BY start_at DESC`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Pause
	for rows.Next() {
		p, err := scanPause(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

func (r pauses) Active(ctx context.Context, ws string, now time.Time) (*domain.Pause, error) {
	return scanPause(r.q.QueryRowContext(ctx, `SELECT `+pauseCols+` FROM pauses WHERE workspace_id = ? AND start_at <= ? AND end_at > ? ORDER BY end_at DESC LIMIT 1`, ws, ts(now), ts(now)))
}

// ---- oauth ----

type oauth struct{ q querier }

func (r oauth) CreateClient(ctx context.Context, c *domain.OAuthClient) error {
	if c.ID == "" {
		c.ID = domain.NewID()
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO oauth_clients(id, workspace_id, name, redirect_uris, created_at) VALUES (?,?,?,?,?)`,
		c.ID, c.WorkspaceID, c.Name, js(c.RedirectURIs), ts(c.CreatedAt))
	return err
}

func (r oauth) GetClient(ctx context.Context, id string) (*domain.OAuthClient, error) {
	var c domain.OAuthClient
	var uris string
	var ct int64
	err := r.q.QueryRowContext(ctx, `SELECT id, workspace_id, name, redirect_uris, created_at FROM oauth_clients WHERE id = ?`, id).Scan(&c.ID, &c.WorkspaceID, &c.Name, &uris, &ct)
	if err != nil {
		return nil, notFound(err)
	}
	unjs(uris, &c.RedirectURIs)
	c.CreatedAt = tm(ct)
	return &c, nil
}

func (r oauth) PutCode(ctx context.Context, c *domain.OAuthCode) error {
	_, err := r.q.ExecContext(ctx, `INSERT INTO oauth_codes(code_hash, workspace_id, client_id, agent_id, redirect_uri, challenge, scopes, resource, expires_at) VALUES (?,?,?,?,?,?,?,?,?)`,
		c.CodeHash, c.WorkspaceID, c.ClientID, c.AgentID, c.RedirectURI, c.Challenge, js(c.Scopes), c.Resource, ts(c.ExpiresAt))
	return err
}

func (r oauth) TakeCode(ctx context.Context, hash string) (*domain.OAuthCode, error) {
	var c domain.OAuthCode
	var scopes string
	var e int64
	err := r.q.QueryRowContext(ctx, `SELECT code_hash, workspace_id, client_id, agent_id, redirect_uri, challenge, scopes, resource, expires_at FROM oauth_codes WHERE code_hash = ?`, hash).
		Scan(&c.CodeHash, &c.WorkspaceID, &c.ClientID, &c.AgentID, &c.RedirectURI, &c.Challenge, &scopes, &c.Resource, &e)
	if err != nil {
		return nil, notFound(err)
	}
	if _, err := r.q.ExecContext(ctx, `DELETE FROM oauth_codes WHERE code_hash = ?`, hash); err != nil {
		return nil, err
	}
	unjs(scopes, &c.Scopes)
	c.ExpiresAt = tm(e)
	return &c, nil
}

// ---- sync state ----

type syncs struct{ q querier }

func (r syncs) Get(ctx context.Context, key string) (*domain.SyncState, error) {
	var s domain.SyncState
	var u int64
	err := r.q.QueryRowContext(ctx, `SELECT key, etag, modified, cursor, updated_at FROM sync_state WHERE key = ?`, key).Scan(&s.Key, &s.ETag, &s.Modified, &s.Cursor, &u)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	s.UpdatedAt = tm(u)
	return &s, nil
}

func (r syncs) Put(ctx context.Context, s *domain.SyncState) error {
	s.UpdatedAt = time.Now().UTC()
	_, err := r.q.ExecContext(ctx, `INSERT INTO sync_state(key, etag, modified, cursor, updated_at) VALUES (?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET etag=excluded.etag, modified=excluded.modified, cursor=excluded.cursor, updated_at=excluded.updated_at`,
		s.Key, s.ETag, s.Modified, s.Cursor, ts(s.UpdatedAt))
	return err
}
