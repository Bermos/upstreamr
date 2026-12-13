// Package store defines the persistence interfaces of upstreamr. Domain
// packages depend only on these interfaces. store/sqlite is the only backend
// for now; another backend (for example Postgres) implements the same
// interfaces and must pass the shared contract tests in store/storetest.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/Bermos/upstreamr/internal/domain"
)

// ErrNotFound is returned when a record does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when a uniqueness constraint or a precondition fails.
var ErrConflict = errors.New("conflict")

// Store is the root of all repositories.
type Store interface {
	Workspaces() Workspaces
	Users() Users
	Repos() Repos
	Targets() Targets
	Items() Items
	Landings() Landings
	Revisions() Revisions
	Commits() Commits
	Feedback() FeedbackStore
	Actions() Actions
	Approvals() Approvals
	Agents() Agents
	Tokens() Tokens
	Work() Work
	Sessions() Sessions
	Notes() Notes
	Deployments() Deployments
	Builds() Builds
	Events() EventLog
	Pauses() Pauses
	OAuth() OAuth
	Sync() Sync

	// Tx runs fn in a transaction. The Store passed to fn is bound to it.
	Tx(ctx context.Context, fn func(Store) error) error
	Close() error
}

// Workspaces stores workspaces and members.
type Workspaces interface {
	Create(ctx context.Context, w *domain.Workspace) error
	Get(ctx context.Context, id string) (*domain.Workspace, error)
	GetByName(ctx context.Context, name string) (*domain.Workspace, error)
	List(ctx context.Context) ([]domain.Workspace, error)
	UpdateSettings(ctx context.Context, id string, s domain.WorkspaceSettings) error
	AddMember(ctx context.Context, m *domain.Member) error
	Members(ctx context.Context, workspaceID string) ([]domain.Member, error)
	MemberOf(ctx context.Context, userID string) ([]domain.Member, error)
}

// Users stores humans, their forge tokens and web sessions.
type Users interface {
	Upsert(ctx context.Context, u *domain.User) error
	Get(ctx context.Context, id string) (*domain.User, error)
	GetByLogin(ctx context.Context, forge, login string) (*domain.User, error)
	PutToken(ctx context.Context, t *domain.ForgeToken) error
	GetToken(ctx context.Context, userID, forge string) (*domain.ForgeToken, error)
	CreateSession(ctx context.Context, s *domain.WebSession) error
	GetSession(ctx context.Context, id string) (*domain.WebSession, error)
	DeleteSession(ctx context.Context, id string) error
}

// Repos stores repositories.
type Repos interface {
	Upsert(ctx context.Context, r *domain.Repo) error
	Get(ctx context.Context, id string) (*domain.Repo, error)
	GetByForgeID(ctx context.Context, workspaceID, forge string, forgeRepoID int64) (*domain.Repo, error)
	GetByName(ctx context.Context, workspaceID, fullName string) (*domain.Repo, error)
	List(ctx context.Context, workspaceID string) ([]domain.Repo, error)
	Delete(ctx context.Context, id string) error
	MarkSynced(ctx context.Context, id string, at time.Time) error
}

// Targets stores integration targets.
type Targets interface {
	Upsert(ctx context.Context, t *domain.IntegrationTarget) error
	Get(ctx context.Context, id string) (*domain.IntegrationTarget, error)
	List(ctx context.Context, workspaceID string) ([]domain.IntegrationTarget, error)
	Delete(ctx context.Context, id string) error
	// SetDesired replaces the desired set if version matches the stored one.
	SetDesired(ctx context.Context, id string, set []string, version int) error
	SetHead(ctx context.Context, id, sha string) error
}

// ItemFilter selects items.
type ItemFilter struct {
	WorkspaceID  string
	Kind         domain.ItemKind
	Condition    string
	Stage        domain.Stage
	Category     string
	RepoID       string
	OwnerAgent   string
	Query        string
	Archived     *bool
	UpdatedSince time.Time
	Limit        int
}

// Items stores changes and issues.
type Items interface {
	Create(ctx context.Context, it *domain.Item) error
	Get(ctx context.Context, id string) (*domain.Item, error)
	Update(ctx context.Context, it *domain.Item) error
	List(ctx context.Context, f ItemFilter) ([]domain.Item, error)
	Delete(ctx context.Context, id string) error
	Link(ctx context.Context, l *domain.ItemLink) error
	Unlink(ctx context.Context, from, to string, kind domain.ItemLinkKind) error
	Links(ctx context.Context, itemID string) ([]domain.ItemLink, error)
}

// Landings stores PRs and issues linked to items.
type Landings interface {
	Upsert(ctx context.Context, l *domain.Landing) error
	Get(ctx context.Context, id string) (*domain.Landing, error)
	GetByNumber(ctx context.Context, repoID string, number int) (*domain.Landing, error)
	ListByItem(ctx context.Context, itemID string) ([]domain.Landing, error)
	ListByRepo(ctx context.Context, repoID string, openOnly bool) ([]domain.Landing, error)
	FindByHead(ctx context.Context, workspaceID, headRepo, headRef string) ([]domain.Landing, error)
	ListWorkspace(ctx context.Context, workspaceID string) ([]domain.Landing, error)
	Move(ctx context.Context, landingID, itemID string) error
	Delete(ctx context.Context, id string) error
	AddHead(ctx context.Context, h *domain.LandingHead) error
	Heads(ctx context.Context, landingID string) ([]domain.LandingHead, error)
}

// Revisions stores change revisions.
type Revisions interface {
	Create(ctx context.Context, r *domain.Revision) error
	Get(ctx context.Context, id string) (*domain.Revision, error)
	ListByChange(ctx context.Context, changeID string) ([]domain.Revision, error)
	Latest(ctx context.Context, changeID string) (*domain.Revision, error)
	FindByHead(ctx context.Context, changeID, headSHA string) (*domain.Revision, error)
}

// Commits is the patch-id index.
type Commits interface {
	Put(ctx context.Context, c *domain.CommitInfo) error
	Get(ctx context.Context, network, sha string) (*domain.CommitInfo, error)
	FindByPatchID(ctx context.Context, network, patchID string) ([]domain.CommitInfo, error)
}

// FeedbackStore stores feedback items.
type FeedbackStore interface {
	Upsert(ctx context.Context, f *domain.Feedback) (created bool, err error)
	Get(ctx context.Context, id string) (*domain.Feedback, error)
	ListByItem(ctx context.Context, itemID string, openOnly bool) ([]domain.Feedback, error)
	ListOpen(ctx context.Context, workspaceID string) ([]domain.Feedback, error)
	SetState(ctx context.Context, id string, st domain.FeedbackState, revision string) error
}

// ActionFilter selects actions.
type ActionFilter struct {
	WorkspaceID string
	ItemID      string
	Status      []domain.ActionStatus
	Tier        domain.Tier
	Limit       int
}

// Actions stores outward actions.
type Actions interface {
	Create(ctx context.Context, a *domain.Action) error
	Get(ctx context.Context, id string) (*domain.Action, error)
	Update(ctx context.Context, a *domain.Action) error
	List(ctx context.Context, f ActionFilter) ([]domain.Action, error)
	// Transition changes status only when the current status is from.
	Transition(ctx context.Context, id string, from, to domain.ActionStatus) error
}

// Approvals stores approval decisions.
type Approvals interface {
	Create(ctx context.Context, a *domain.Approval) error
	Get(ctx context.Context, id string) (*domain.Approval, error)
	List(ctx context.Context, workspaceID string, limit int) ([]domain.Approval, error)
	ExtendExpiry(ctx context.Context, workspaceID string, notBefore, newExpiry time.Time) error
}

// Agents stores agents.
type Agents interface {
	Create(ctx context.Context, a *domain.Agent) error
	Get(ctx context.Context, id string) (*domain.Agent, error)
	List(ctx context.Context, workspaceID string) ([]domain.Agent, error)
	Update(ctx context.Context, a *domain.Agent) error
	Delete(ctx context.Context, id string) error
	Touch(ctx context.Context, id string, at time.Time) error
}

// Tokens stores agent tokens (hashed).
type Tokens interface {
	Create(ctx context.Context, t *domain.Token) error
	GetByHash(ctx context.Context, hash string) (*domain.Token, error)
	ListByAgent(ctx context.Context, agentID string) ([]domain.Token, error)
	Revoke(ctx context.Context, id string, at time.Time) error
	Touch(ctx context.Context, id string, at time.Time) error
}

// Work stores agent inbox work items.
type Work interface {
	// Enqueue coalesces into an existing queued item for the same agent and
	// item, or creates a new one.
	Enqueue(ctx context.Context, w *domain.WorkItem) (*domain.WorkItem, error)
	Get(ctx context.Context, id string) (*domain.WorkItem, error)
	Ready(ctx context.Context, agentID string, now time.Time, urgentOnly bool, limit int) ([]domain.WorkItem, error)
	List(ctx context.Context, workspaceID string, status []domain.WorkStatus, limit int) ([]domain.WorkItem, error)
	SetStatus(ctx context.Context, id string, st domain.WorkStatus) error
	// Requeue puts a claimed item back in the queue, ready at readyAt.
	Requeue(ctx context.Context, id string, readyAt time.Time) error
	MarkDelivered(ctx context.Context, id, via, sessionURL string, at time.Time) error
	// PendingPush returns ready queued items that have not been pushed yet.
	PendingPush(ctx context.Context, now time.Time) ([]domain.WorkItem, error)
}

// Sessions stores agent sessions and leases.
type Sessions interface {
	Upsert(ctx context.Context, s *domain.Session) error
	ListByAgent(ctx context.Context, agentID string) ([]domain.Session, error)
	// Claim takes or renews a lease. It fails with ErrConflict when another
	// agent holds an unexpired lease.
	Claim(ctx context.Context, l *domain.Lease, now time.Time) error
	Release(ctx context.Context, itemID, agentID string) error
	Lease(ctx context.Context, itemID string, now time.Time) (*domain.Lease, error)
}

// Notes stores dossier notes.
type Notes interface {
	Create(ctx context.Context, n *domain.Note) error
	ListByItem(ctx context.Context, itemID string) ([]domain.Note, error)
}

// Deployments stores deployment observations.
type Deployments interface {
	Create(ctx context.Context, d *domain.Deployment) error
	Latest(ctx context.Context, workspaceID, environment string) (*domain.Deployment, error)
	List(ctx context.Context, workspaceID string, limit int) ([]domain.Deployment, error)
}

// Builds stores L3 integration builds.
type Builds interface {
	Create(ctx context.Context, b *domain.Build) error
	Get(ctx context.Context, id string) (*domain.Build, error)
	Update(ctx context.Context, b *domain.Build) error
	ListByTarget(ctx context.Context, targetID string, limit int) ([]domain.Build, error)
	NextSeq(ctx context.Context, targetID string) (int, error)
	FindBySHA(ctx context.Context, workspaceID, sha string) (*domain.Build, error)
}

// EventFilter selects events.
type EventFilter struct {
	WorkspaceID string
	ItemID      string
	AfterSeq    int64
	Limit       int
}

// EventLog is the append-only event log.
type EventLog interface {
	// Append stores an event. When DedupKey is set and already present the
	// call returns (false, nil).
	Append(ctx context.Context, e *domain.Event) (bool, error)
	List(ctx context.Context, f EventFilter) ([]domain.Event, error)
}

// Pauses stores pause windows.
type Pauses interface {
	Create(ctx context.Context, p *domain.Pause) error
	Update(ctx context.Context, p *domain.Pause) error
	Delete(ctx context.Context, id string) error
	List(ctx context.Context, workspaceID string) ([]domain.Pause, error)
	Active(ctx context.Context, workspaceID string, now time.Time) (*domain.Pause, error)
}

// OAuth stores MCP OAuth clients and codes.
type OAuth interface {
	CreateClient(ctx context.Context, c *domain.OAuthClient) error
	GetClient(ctx context.Context, id string) (*domain.OAuthClient, error)
	PutCode(ctx context.Context, c *domain.OAuthCode) error
	// TakeCode returns and deletes a code.
	TakeCode(ctx context.Context, hash string) (*domain.OAuthCode, error)
}

// Sync stores polling cursors and ETags.
type Sync interface {
	Get(ctx context.Context, key string) (*domain.SyncState, error)
	Put(ctx context.Context, s *domain.SyncState) error
}
