package sqlite

import (
	"context"
	"strings"
	"time"

	"github.com/Bermos/upstreamr/internal/domain"
	"github.com/Bermos/upstreamr/internal/store"
)

// ---- workspaces ----

type workspaces struct{ q querier }

func (r workspaces) Create(ctx context.Context, w *domain.Workspace) error {
	if w.ID == "" {
		w.ID = domain.NewID()
	}
	if w.CreatedAt.IsZero() {
		w.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO workspaces(id, name, settings, created_at) VALUES (?,?,?,?)`,
		w.ID, w.Name, js(w.Settings), ts(w.CreatedAt))
	if isUnique(err) {
		return store.ErrConflict
	}
	return err
}

func scanWorkspace(s scanner) (*domain.Workspace, error) {
	var w domain.Workspace
	var settings string
	var created int64
	if err := s.Scan(&w.ID, &w.Name, &settings, &created); err != nil {
		return nil, notFound(err)
	}
	unjs(settings, &w.Settings)
	w.CreatedAt = tm(created)
	return &w, nil
}

func (r workspaces) Get(ctx context.Context, id string) (*domain.Workspace, error) {
	return scanWorkspace(r.q.QueryRowContext(ctx, `SELECT id, name, settings, created_at FROM workspaces WHERE id = ?`, id))
}

func (r workspaces) GetByName(ctx context.Context, name string) (*domain.Workspace, error) {
	return scanWorkspace(r.q.QueryRowContext(ctx, `SELECT id, name, settings, created_at FROM workspaces WHERE name = ?`, name))
}

func (r workspaces) List(ctx context.Context) ([]domain.Workspace, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT id, name, settings, created_at FROM workspaces ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *w)
	}
	return out, rows.Err()
}

func (r workspaces) UpdateSettings(ctx context.Context, id string, s domain.WorkspaceSettings) error {
	return mustAffect(r.q.ExecContext(ctx, `UPDATE workspaces SET settings = ? WHERE id = ?`, js(s), id))
}

func (r workspaces) AddMember(ctx context.Context, m *domain.Member) error {
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO members(workspace_id, user_id, role, created_at) VALUES (?,?,?,?)
		ON CONFLICT(workspace_id, user_id) DO UPDATE SET role = excluded.role`, m.WorkspaceID, m.UserID, m.Role, ts(m.CreatedAt))
	return err
}

func (r workspaces) members(ctx context.Context, where string, arg string) ([]domain.Member, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT m.workspace_id, m.user_id, u.login, m.role, m.created_at FROM members m JOIN users u ON u.id = m.user_id WHERE `+where+` ORDER BY u.login`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Member
	for rows.Next() {
		var m domain.Member
		var c int64
		if err := rows.Scan(&m.WorkspaceID, &m.UserID, &m.Login, &m.Role, &c); err != nil {
			return nil, err
		}
		m.CreatedAt = tm(c)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r workspaces) Members(ctx context.Context, workspaceID string) ([]domain.Member, error) {
	return r.members(ctx, "m.workspace_id = ?", workspaceID)
}

func (r workspaces) MemberOf(ctx context.Context, userID string) ([]domain.Member, error) {
	return r.members(ctx, "m.user_id = ?", userID)
}

// ---- users ----

type users struct{ q querier }

func (r users) Upsert(ctx context.Context, u *domain.User) error {
	if u.CreatedAt.IsZero() {
		u.CreatedAt = time.Now().UTC()
	}
	existing, err := r.byForgeID(ctx, u.Forge, u.ForgeID)
	if err == nil {
		u.ID = existing.ID
		u.CreatedAt = existing.CreatedAt
		_, err = r.q.ExecContext(ctx, `UPDATE users SET login = ?, name = ?, avatar_url = ? WHERE id = ?`, u.Login, u.Name, u.AvatarURL, u.ID)
		return err
	}
	if u.ID == "" {
		u.ID = domain.NewID()
	}
	_, err = r.q.ExecContext(ctx, `INSERT INTO users(id, forge, forge_id, login, name, avatar_url, created_at) VALUES (?,?,?,?,?,?,?)`,
		u.ID, u.Forge, u.ForgeID, u.Login, u.Name, u.AvatarURL, ts(u.CreatedAt))
	return err
}

const userCols = `id, forge, forge_id, login, name, avatar_url, created_at`

func scanUser(s scanner) (*domain.User, error) {
	var u domain.User
	var c int64
	if err := s.Scan(&u.ID, &u.Forge, &u.ForgeID, &u.Login, &u.Name, &u.AvatarURL, &c); err != nil {
		return nil, notFound(err)
	}
	u.CreatedAt = tm(c)
	return &u, nil
}

func (r users) byForgeID(ctx context.Context, forge string, id int64) (*domain.User, error) {
	return scanUser(r.q.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE forge = ? AND forge_id = ?`, forge, id))
}

func (r users) Get(ctx context.Context, id string) (*domain.User, error) {
	return scanUser(r.q.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (r users) GetByLogin(ctx context.Context, forge, login string) (*domain.User, error) {
	return scanUser(r.q.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE forge = ? AND lower(login) = lower(?)`, forge, login))
}

func (r users) PutToken(ctx context.Context, t *domain.ForgeToken) error {
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO forge_tokens(user_id, forge, scopes, ciphertext, updated_at) VALUES (?,?,?,?,?)
		ON CONFLICT(user_id, forge) DO UPDATE SET scopes = excluded.scopes, ciphertext = excluded.ciphertext, updated_at = excluded.updated_at`,
		t.UserID, t.Forge, t.Scopes, t.Ciphertext, ts(t.UpdatedAt))
	return err
}

func (r users) GetToken(ctx context.Context, userID, forge string) (*domain.ForgeToken, error) {
	var t domain.ForgeToken
	var u int64
	err := r.q.QueryRowContext(ctx, `SELECT user_id, forge, scopes, ciphertext, updated_at FROM forge_tokens WHERE user_id = ? AND forge = ?`, userID, forge).
		Scan(&t.UserID, &t.Forge, &t.Scopes, &t.Ciphertext, &u)
	if err != nil {
		return nil, notFound(err)
	}
	t.UpdatedAt = tm(u)
	return &t, nil
}

func (r users) CreateSession(ctx context.Context, s *domain.WebSession) error {
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now().UTC()
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO web_sessions(id, user_id, device, expires_at, created_at) VALUES (?,?,?,?,?)`,
		s.ID, s.UserID, s.Device, ts(s.ExpiresAt), ts(s.CreatedAt))
	return err
}

func (r users) GetSession(ctx context.Context, id string) (*domain.WebSession, error) {
	var s domain.WebSession
	var e, c int64
	err := r.q.QueryRowContext(ctx, `SELECT id, user_id, device, expires_at, created_at FROM web_sessions WHERE id = ?`, id).
		Scan(&s.ID, &s.UserID, &s.Device, &e, &c)
	if err != nil {
		return nil, notFound(err)
	}
	s.ExpiresAt, s.CreatedAt = tm(e), tm(c)
	return &s, nil
}

func (r users) DeleteSession(ctx context.Context, id string) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM web_sessions WHERE id = ?`, id)
	return err
}

// ---- repos ----

type repos struct{ q querier }

const repoCols = `id, workspace_id, forge, forge_repo_id, full_name, role, upstream_repo_id, default_branch, clone_url, html_url, last_synced_at, created_at`

func scanRepo(s scanner) (*domain.Repo, error) {
	var r domain.Repo
	var role string
	var ls, c int64
	if err := s.Scan(&r.ID, &r.WorkspaceID, &r.Forge, &r.ForgeRepoID, &r.FullName, &role, &r.UpstreamRepoID, &r.DefaultBranch, &r.CloneURL, &r.HTMLURL, &ls, &c); err != nil {
		return nil, notFound(err)
	}
	r.Role = domain.RepoRole(role)
	r.LastSyncedAt, r.CreatedAt = tm(ls), tm(c)
	return &r, nil
}

func (r repos) Upsert(ctx context.Context, x *domain.Repo) error {
	now := time.Now().UTC()
	if x.CreatedAt.IsZero() {
		x.CreatedAt = now
	}
	existing, err := r.GetByForgeID(ctx, x.WorkspaceID, x.Forge, x.ForgeRepoID)
	if err == nil {
		x.ID = existing.ID
		x.CreatedAt = existing.CreatedAt
		if x.LastSyncedAt.IsZero() {
			x.LastSyncedAt = existing.LastSyncedAt
		}
		if existing.FullName != x.FullName {
			// keep rename history
			if _, err := r.q.ExecContext(ctx, `UPDATE repo_names SET valid_to = ? WHERE repo_id = ? AND valid_to = 0`, ts(now), x.ID); err != nil {
				return err
			}
			if _, err := r.q.ExecContext(ctx, `INSERT INTO repo_names(repo_id, full_name, valid_from) VALUES (?,?,?)`, x.ID, x.FullName, ts(now)); err != nil {
				return err
			}
		}
		_, err = r.q.ExecContext(ctx, `UPDATE repos SET full_name=?, role=?, upstream_repo_id=?, default_branch=?, clone_url=?, html_url=?, last_synced_at=? WHERE id=?`,
			x.FullName, string(x.Role), x.UpstreamRepoID, x.DefaultBranch, x.CloneURL, x.HTMLURL, ts(x.LastSyncedAt), x.ID)
		return err
	}
	if err != store.ErrNotFound {
		return err
	}
	if x.ID == "" {
		x.ID = domain.NewID()
	}
	if _, err := r.q.ExecContext(ctx, `INSERT INTO repos(`+repoCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.ID, x.WorkspaceID, x.Forge, x.ForgeRepoID, x.FullName, string(x.Role), x.UpstreamRepoID, x.DefaultBranch, x.CloneURL, x.HTMLURL, ts(x.LastSyncedAt), ts(x.CreatedAt)); err != nil {
		return err
	}
	_, err = r.q.ExecContext(ctx, `INSERT INTO repo_names(repo_id, full_name, valid_from) VALUES (?,?,?)`, x.ID, x.FullName, ts(now))
	return err
}

func (r repos) Get(ctx context.Context, id string) (*domain.Repo, error) {
	return scanRepo(r.q.QueryRowContext(ctx, `SELECT `+repoCols+` FROM repos WHERE id = ?`, id))
}

func (r repos) GetByForgeID(ctx context.Context, ws, forge string, id int64) (*domain.Repo, error) {
	return scanRepo(r.q.QueryRowContext(ctx, `SELECT `+repoCols+` FROM repos WHERE workspace_id = ? AND forge = ? AND forge_repo_id = ?`, ws, forge, id))
}

func (r repos) GetByName(ctx context.Context, ws, name string) (*domain.Repo, error) {
	x, err := scanRepo(r.q.QueryRowContext(ctx, `SELECT `+repoCols+` FROM repos WHERE workspace_id = ? AND lower(full_name) = lower(?)`, ws, name))
	if err != store.ErrNotFound {
		return x, err
	}
	// fall back to rename history
	return scanRepo(r.q.QueryRowContext(ctx, `SELECT `+prefixed("r.", repoCols)+` FROM repos r JOIN repo_names n ON n.repo_id = r.id
		WHERE r.workspace_id = ? AND lower(n.full_name) = lower(?) ORDER BY n.valid_from DESC LIMIT 1`, ws, name))
}

func prefixed(p, cols string) string {
	parts := strings.Split(cols, ",")
	for i, c := range parts {
		parts[i] = p + strings.TrimSpace(c)
	}
	return strings.Join(parts, ", ")
}

func (r repos) List(ctx context.Context, ws string) ([]domain.Repo, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+repoCols+` FROM repos WHERE workspace_id = ? ORDER BY full_name`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.Repo
	for rows.Next() {
		x, err := scanRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *x)
	}
	return out, rows.Err()
}

func (r repos) Delete(ctx context.Context, id string) error {
	return mustAffect(r.q.ExecContext(ctx, `DELETE FROM repos WHERE id = ?`, id))
}

func (r repos) MarkSynced(ctx context.Context, id string, at time.Time) error {
	_, err := r.q.ExecContext(ctx, `UPDATE repos SET last_synced_at = ? WHERE id = ?`, ts(at), id)
	return err
}

// ---- integration targets ----

type targets struct{ q querier }

const targetCols = `id, workspace_id, repo_id, branch, base_ref, environment, build_mode, reconcile, desired_set, desired_version, head_sha, created_at`

func scanTarget(s scanner) (*domain.IntegrationTarget, error) {
	var t domain.IntegrationTarget
	var mode, set string
	var rec int
	var c int64
	if err := s.Scan(&t.ID, &t.WorkspaceID, &t.RepoID, &t.Branch, &t.BaseRef, &t.Environment, &mode, &rec, &set, &t.DesiredVersion, &t.HeadSHA, &c); err != nil {
		return nil, notFound(err)
	}
	t.BuildMode = domain.BuildMode(mode)
	t.Reconcile = rec == 1
	unjs(set, &t.DesiredSet)
	if t.DesiredSet == nil {
		t.DesiredSet = []string{}
	}
	t.CreatedAt = tm(c)
	return &t, nil
}

func (r targets) Upsert(ctx context.Context, t *domain.IntegrationTarget) error {
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now().UTC()
	}
	if t.BuildMode == "" {
		t.BuildMode = domain.BuildMerge
	}
	if t.DesiredSet == nil {
		t.DesiredSet = []string{}
	}
	var existingID string
	err := r.q.QueryRowContext(ctx, `SELECT id FROM integration_targets WHERE repo_id = ? AND branch = ?`, t.RepoID, t.Branch).Scan(&existingID)
	if err == nil {
		t.ID = existingID
		_, err = r.q.ExecContext(ctx, `UPDATE integration_targets SET base_ref=?, environment=?, build_mode=?, reconcile=? WHERE id=?`,
			t.BaseRef, t.Environment, string(t.BuildMode), b2i(t.Reconcile), t.ID)
		return err
	}
	if t.ID == "" {
		t.ID = domain.NewID()
	}
	_, err = r.q.ExecContext(ctx, `INSERT INTO integration_targets(`+targetCols+`) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.WorkspaceID, t.RepoID, t.Branch, t.BaseRef, t.Environment, string(t.BuildMode), b2i(t.Reconcile), js(t.DesiredSet), t.DesiredVersion, t.HeadSHA, ts(t.CreatedAt))
	return err
}

func (r targets) Get(ctx context.Context, id string) (*domain.IntegrationTarget, error) {
	return scanTarget(r.q.QueryRowContext(ctx, `SELECT `+targetCols+` FROM integration_targets WHERE id = ?`, id))
}

func (r targets) List(ctx context.Context, ws string) ([]domain.IntegrationTarget, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+targetCols+` FROM integration_targets WHERE workspace_id = ? ORDER BY created_at`, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.IntegrationTarget
	for rows.Next() {
		t, err := scanTarget(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *t)
	}
	return out, rows.Err()
}

func (r targets) Delete(ctx context.Context, id string) error {
	return mustAffect(r.q.ExecContext(ctx, `DELETE FROM integration_targets WHERE id = ?`, id))
}

func (r targets) SetDesired(ctx context.Context, id string, set []string, version int) error {
	if set == nil {
		set = []string{}
	}
	res, err := r.q.ExecContext(ctx, `UPDATE integration_targets SET desired_set = ?, desired_version = desired_version + 1 WHERE id = ? AND desired_version = ?`, js(set), id, version)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		if _, err := r.Get(ctx, id); err != nil {
			return err
		}
		return store.ErrConflict
	}
	return nil
}

func (r targets) SetHead(ctx context.Context, id, sha string) error {
	_, err := r.q.ExecContext(ctx, `UPDATE integration_targets SET head_sha = ? WHERE id = ?`, sha, id)
	return err
}
