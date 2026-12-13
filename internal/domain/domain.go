// Package domain holds the core types of upstreamr. It has no dependencies on
// storage, forges or transport, so every other package can share it.
package domain

import (
	"crypto/rand"
	"encoding/json"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"
)

// NewID returns a new sortable unique id (ULID).
func NewID() string {
	return ulid.MustNew(ulid.Timestamp(time.Now()), rand.Reader).String()
}

// Workspace is the tenant boundary.
type Workspace struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Settings  WorkspaceSettings `json:"settings"`
	CreatedAt time.Time         `json:"created_at"`
}

// WorkspaceSettings holds per-workspace configuration that is edited in the UI.
type WorkspaceSettings struct {
	Schedule   Schedule   `json:"schedule"`
	Categories []Category `json:"categories,omitempty"`
	Policies   Policies   `json:"policies"`
	// DefaultAgentID receives work items for items no agent owns.
	DefaultAgentID string `json:"default_agent_id,omitempty"`
	// DebounceSeconds is the quiet window used to coalesce events per item.
	DebounceSeconds int `json:"debounce_seconds"`
}

// Category derives an item category from its title (conventional commit scopes).
type Category struct {
	Match    string `json:"match" yaml:"match"`
	Category string `json:"category" yaml:"category"`
}

// Policies configure automatic decisions.
type Policies struct {
	// AmberAutoApprove auto-approves amber integration actions when the
	// conditions below hold.
	AmberAutoApprove    bool `json:"amber_auto_approve" yaml:"amber_auto_approve"`
	RequireForkApproval bool `json:"require_fork_approval" yaml:"require_fork_approval"`
	RequireGreenCI      bool `json:"require_green_ci" yaml:"require_green_ci"`
	// ApprovalTTLHours is how long an approval stays valid (default 24).
	ApprovalTTLHours int `json:"approval_ttl_hours" yaml:"approval_ttl_hours"`
}

// Member is a human with access to a workspace.
type Member struct {
	WorkspaceID string    `json:"workspace_id"`
	UserID      string    `json:"user_id"`
	Login       string    `json:"login"`
	Role        string    `json:"role"` // owner | member
	CreatedAt   time.Time `json:"created_at"`
}

// User is a human identity (GitHub account).
type User struct {
	ID        string    `json:"id"`
	Forge     string    `json:"forge"`
	ForgeID   int64     `json:"forge_id"`
	Login     string    `json:"login"`
	Name      string    `json:"name"`
	AvatarURL string    `json:"avatar_url"`
	CreatedAt time.Time `json:"created_at"`
}

// ForgeToken is an encrypted OAuth token of a user for a forge.
type ForgeToken struct {
	UserID     string    `json:"user_id"`
	Forge      string    `json:"forge"`
	Scopes     string    `json:"scopes"`
	Ciphertext []byte    `json:"-"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// RepoRole says whether a repo is an upstream or a fork.
type RepoRole string

const (
	RoleUpstream RepoRole = "upstream"
	RoleFork     RepoRole = "fork"
)

// Repo is a repository on a forge, keyed by the forge's immutable id.
type Repo struct {
	ID             string    `json:"id"`
	WorkspaceID    string    `json:"workspace_id"`
	Forge          string    `json:"forge"` // github
	ForgeRepoID    int64     `json:"forge_repo_id"`
	FullName       string    `json:"full_name"`
	Role           RepoRole  `json:"role"`
	UpstreamRepoID string    `json:"upstream_repo_id,omitempty"`
	DefaultBranch  string    `json:"default_branch"`
	CloneURL       string    `json:"clone_url"`
	HTMLURL        string    `json:"html_url"`
	LastSyncedAt   time.Time `json:"last_synced_at"`
	CreatedAt      time.Time `json:"created_at"`
}

// Owner returns the owner part of FullName.
func (r Repo) Owner() string { o, _, _ := strings.Cut(r.FullName, "/"); return o }

// Name returns the name part of FullName.
func (r Repo) Name() string { _, n, _ := strings.Cut(r.FullName, "/"); return n }

// BuildMode is how the integration branch is derived (L3).
type BuildMode string

const (
	BuildMerge  BuildMode = "merge"
	BuildReplay BuildMode = "replay"
)

// IntegrationTarget is a fork branch that production deploys from.
type IntegrationTarget struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	RepoID      string    `json:"repo_id"`
	Branch      string    `json:"branch"`
	BaseRef     string    `json:"base_ref"` // e.g. upstream/main
	Environment string    `json:"environment"`
	BuildMode   BuildMode `json:"build_mode"`
	// Reconcile enables L3: the branch is derived from the desired set.
	Reconcile bool `json:"reconcile"`
	// DesiredSet is the ordered list of change ids to include (L3).
	DesiredSet     []string  `json:"desired_set"`
	DesiredVersion int       `json:"desired_version"`
	HeadSHA        string    `json:"head_sha"`
	CreatedAt      time.Time `json:"created_at"`
}

// ItemKind distinguishes changes from issues.
type ItemKind string

const (
	KindChange ItemKind = "change"
	KindIssue  ItemKind = "issue"
)

// Condition names (section 3 of the design).
const (
	CondForkApproved   = "ForkApproved"
	CondIntegrated     = "Integrated"
	CondDeployed       = "Deployed"
	CondUpstreamOpen   = "UpstreamOpen"
	CondUpstreamMerged = "UpstreamMerged"
	CondUpstreamClosed = "UpstreamClosed"
	CondDrifted        = "Drifted"
	CondConflicted     = "Conflicted"
	CondNeedsYou       = "NeedsYou"
	CondNeedsAgent     = "NeedsAgent"
	CondDropped        = "Dropped"
	CondAwaitingReply  = "AwaitingReply"
	CondLinked         = "Linked"
	CondCIFailing      = "CIFailing"
)

// Condition is a Kubernetes-style status condition.
type Condition struct {
	Type    string    `json:"type"`
	Status  bool      `json:"status"`
	Reason  string    `json:"reason,omitempty"`
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since"`
}

// Conditions is a set of conditions keyed by type.
type Conditions map[string]Condition

// True reports whether the condition is present and true.
func (c Conditions) True(t string) bool { return c[t].Status }

// Set updates a condition, keeping Since when the status did not change.
func (c Conditions) Set(t string, status bool, reason, msg string, now time.Time) {
	old, ok := c[t]
	since := now
	if ok && old.Status == status {
		since = old.Since
	}
	c[t] = Condition{Type: t, Status: status, Reason: reason, Message: msg, Since: since}
}

// Stage is the dashboard lane derived from conditions.
type Stage string

const (
	StageReview      Stage = "review"
	StageIntegrated  Stage = "integrated"
	StageDeployed    Stage = "deployed"
	StageUpstream    Stage = "upstream"
	StageMerged      Stage = "merged"
	StageDropped     Stage = "dropped"
	StageIssueFork   Stage = "fork"
	StageIssueOpen   Stage = "open"
	StageIssueAnswer Stage = "answered"
	StageIssueClosed Stage = "closed"
)

// Item is a tracked change or issue.
type Item struct {
	ID                string     `json:"id"`
	WorkspaceID       string     `json:"workspace_id"`
	Kind              ItemKind   `json:"kind"`
	Title             string     `json:"title"`
	Category          string     `json:"category"`
	Intent            string     `json:"intent"`
	CreatedBy         string     `json:"created_by"`
	OwnerAgentID      string     `json:"owner_agent_id,omitempty"`
	Conditions        Conditions `json:"conditions"`
	Stage             Stage      `json:"stage"`
	StageSince        time.Time  `json:"stage_since"`
	CurrentRevisionID string     `json:"current_revision_id,omitempty"`
	Archived          bool       `json:"archived"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// ItemLinkKind is the kind of a link between items.
type ItemLinkKind string

const (
	LinkFixes        ItemLinkKind = "fixes"
	LinkSupersededBy ItemLinkKind = "superseded_by"
	LinkRelated      ItemLinkKind = "related"
)

// ItemLink links two items.
type ItemLink struct {
	WorkspaceID string       `json:"workspace_id"`
	FromItem    string       `json:"from_item"`
	ToItem      string       `json:"to_item"`
	Kind        ItemLinkKind `json:"kind"`
	CreatedAt   time.Time    `json:"created_at"`
}

// LandingKind is the forge object kind.
type LandingKind string

const (
	LandingPR    LandingKind = "pr"
	LandingIssue LandingKind = "issue"
)

// Side tells whether a landing is on a fork or upstream.
type Side string

const (
	SideFork     Side = "fork"
	SideUpstream Side = "upstream"
)

// LandingState is a normalised PR or issue state.
type LandingState string

const (
	StateOpen   LandingState = "open"
	StateDraft  LandingState = "draft"
	StateMerged LandingState = "merged"
	StateClosed LandingState = "closed"
)

// IsMerged reports a merged PR.
func (s LandingState) IsMerged() bool { return s == StateMerged }

// IsOpen reports an open or draft landing.
func (s LandingState) IsOpen() bool { return s == StateOpen || s == StateDraft }

// Landing is a PR or issue that carries all or part of an item.
type Landing struct {
	ID          string       `json:"id"`
	WorkspaceID string       `json:"workspace_id"`
	ItemID      string       `json:"item_id"`
	RepoID      string       `json:"repo_id"`
	Number      int          `json:"number"`
	Kind        LandingKind  `json:"kind"`
	Side        Side         `json:"side"`
	Role        string       `json:"role"` // whole | part
	State       LandingState `json:"state"`
	Title       string       `json:"title"`
	Author      string       `json:"author"`
	URL         string       `json:"url"`
	HeadRepo    string       `json:"head_repo,omitempty"`
	HeadRef     string       `json:"head_ref,omitempty"`
	HeadSHA     string       `json:"head_sha,omitempty"`
	BaseRef     string       `json:"base_ref,omitempty"`
	MergeSHA    string       `json:"merge_sha,omitempty"`
	ReviewState string       `json:"review_state,omitempty"` // approved | changes_requested | commented | none
	CIState     string       `json:"ci_state,omitempty"`     // success | failure | pending | none
	StateReason string       `json:"state_reason,omitempty"`
	// Confirmed is false when the linker proposed this link from weak
	// evidence (for example patch-id only) and nobody confirmed it yet.
	Confirmed     bool      `json:"confirmed"`
	LinkEvidence  string    `json:"link_evidence,omitempty"`
	ForgeCreated  time.Time `json:"forge_created_at"`
	ForgeUpdated  time.Time `json:"forge_updated_at"`
	ForgeClosedAt time.Time `json:"forge_closed_at"`
	CreatedAt     time.Time `json:"created_at"`
}

// LandingHead records a head SHA a PR had at some point.
type LandingHead struct {
	LandingID  string    `json:"landing_id"`
	SHA        string    `json:"sha"`
	ObservedAt time.Time `json:"observed_at"`
	Cause      string    `json:"cause"`
}

// Revision is a snapshot of a change's content.
type Revision struct {
	ID              string    `json:"id"`
	WorkspaceID     string    `json:"workspace_id"`
	ChangeID        string    `json:"change_id"`
	Seq             int       `json:"seq"`
	LandingID       string    `json:"landing_id"`
	HeadSHA         string    `json:"head_sha"`
	BaseSHA         string    `json:"base_sha"`
	CommitSHAs      []string  `json:"commit_shas"`
	PatchIDs        []string  `json:"patch_ids"`
	CombinedPatchID string    `json:"combined_patch_id"`
	RebaseOf        string    `json:"rebase_of,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// CommitInfo is an indexed commit in a repo network.
type CommitInfo struct {
	Network      string            `json:"network"`
	SHA          string            `json:"sha"`
	PatchID      string            `json:"patch_id"`
	FilePatchIDs map[string]string `json:"file_patch_ids"`
	Subject      string            `json:"subject"`
	AuthoredAt   time.Time         `json:"authored_at"`
}

// FeedbackState is the state of a feedback item.
type FeedbackState string

const (
	FeedbackOpen      FeedbackState = "open"
	FeedbackAddressed FeedbackState = "addressed"
	FeedbackWontfix   FeedbackState = "wontfix"
	FeedbackHuman     FeedbackState = "needs_human"
)

// Feedback is something that needs a response.
type Feedback struct {
	ID                  string        `json:"id"`
	WorkspaceID         string        `json:"workspace_id"`
	ItemID              string        `json:"item_id"`
	LandingID           string        `json:"landing_id"`
	SourceKind          string        `json:"source_kind"` // review | review_comment | issue_comment | check | rejection
	SourceID            string        `json:"source_id"`
	Author              string        `json:"author"`
	Body                string        `json:"body"`
	URL                 string        `json:"url"`
	Path                string        `json:"path,omitempty"`
	Line                int           `json:"line,omitempty"`
	State               FeedbackState `json:"state"`
	AddressedInRevision string        `json:"addressed_in_revision,omitempty"`
	CreatedAt           time.Time     `json:"created_at"`
	UpdatedAt           time.Time     `json:"updated_at"`
}

// Tier is the approval tier of an action.
type Tier string

const (
	TierGreen Tier = "green"
	TierAmber Tier = "amber"
	TierRed   Tier = "red"
)

// ActionStatus is the lifecycle of an action.
type ActionStatus string

const (
	ActionPending   ActionStatus = "pending"
	ActionApproved  ActionStatus = "approved"
	ActionRejected  ActionStatus = "rejected"
	ActionExecuting ActionStatus = "executing"
	ActionExecuted  ActionStatus = "executed"
	ActionFailed    ActionStatus = "failed"
	ActionCancelled ActionStatus = "cancelled"
)

// Action is anything upstreamr does to the outside world.
type Action struct {
	ID          string          `json:"id"`
	WorkspaceID string          `json:"workspace_id"`
	ItemID      string          `json:"item_id"`
	Kind        string          `json:"kind"`
	Tier        Tier            `json:"tier"`
	Payload     json.RawMessage `json:"payload"` // canonical json
	ContentHash string          `json:"content_hash"`
	Status      ActionStatus    `json:"status"`
	RequestedBy string          `json:"requested_by"` // agent:<id> | user:<id> | system
	ApprovalID  string          `json:"approval_id,omitempty"`
	Note        string          `json:"note,omitempty"` // rejection note
	ResultURL   string          `json:"result_url,omitempty"`
	Error       string          `json:"error,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// Approval is one approval decision covering a batch of action hashes.
type Approval struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	UserID      string    `json:"user_id"`
	Device      string    `json:"device"`
	Decision    string    `json:"decision"` // approve | reject
	ActionIDs   []string  `json:"action_ids"`
	Hashes      []string  `json:"hashes"`
	DecidedAt   time.Time `json:"decided_at"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// ClientKind selects the wake delivery adapter for an agent.
type ClientKind string

const (
	ClientClaudeProject   ClientKind = "claude-project"
	ClientClaudeCodeCloud ClientKind = "claude-code-cloud"
	ClientClaudeCodeLocal ClientKind = "claude-code-local"
	ClientOther           ClientKind = "other"
)

// Agent is an agent identity.
type Agent struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"workspace_id"`
	Name        string     `json:"name"`
	ClientKind  ClientKind `json:"client_kind"`
	// Delivery is the push adapter: none | routine | fork-comment | channel.
	Delivery string `json:"delivery"`
	// RoutineID and RoutineTokenCipher configure the routine adapter.
	RoutineID          string    `json:"routine_id,omitempty"`
	RoutineTokenCipher []byte    `json:"-"`
	HasRoutineToken    bool      `json:"has_routine_token"`
	Schedule           *Schedule `json:"schedule,omitempty"` // override
	CreatedAt          time.Time `json:"created_at"`
	LastSeenAt         time.Time `json:"last_seen_at"`
}

// Token scopes.
const (
	ScopeItemsRead      = "items:read"
	ScopeItemsWrite     = "items:write"
	ScopeActionsRequest = "actions:request"
	ScopeActionsGreen   = "actions:green"
)

// AllScopes lists the scopes an agent token can carry.
var AllScopes = []string{ScopeItemsRead, ScopeItemsWrite, ScopeActionsRequest, ScopeActionsGreen}

// Token is an agent credential. Only its hash is stored.
type Token struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	AgentID     string    `json:"agent_id"`
	Name        string    `json:"name"`
	Kind        string    `json:"kind"` // static | oauth_access | oauth_refresh
	Hash        string    `json:"-"`
	Scopes      []string  `json:"scopes"`
	ItemFilter  []string  `json:"item_filter,omitempty"` // repo full names
	ClientID    string    `json:"client_id,omitempty"`
	ExpiresAt   time.Time `json:"expires_at"`
	LastUsedAt  time.Time `json:"last_used_at"`
	RevokedAt   time.Time `json:"revoked_at"`
	CreatedAt   time.Time `json:"created_at"`
}

// HasScope reports whether the token carries a scope.
func (t Token) HasScope(s string) bool {
	for _, x := range t.Scopes {
		if x == s {
			return true
		}
	}
	return false
}

// WorkStatus is the state of a work item.
type WorkStatus string

const (
	WorkQueued  WorkStatus = "queued"
	WorkClaimed WorkStatus = "claimed"
	WorkDone    WorkStatus = "done"
)

// WorkItem is an entry in an agent's inbox.
type WorkItem struct {
	ID          string     `json:"id"`
	WorkspaceID string     `json:"workspace_id"`
	AgentID     string     `json:"agent_id"`
	ItemID      string     `json:"item_id,omitempty"`
	Reason      string     `json:"reason"`
	Details     []string   `json:"details"`
	Urgent      bool       `json:"urgent"`
	Status      WorkStatus `json:"status"`
	// ReadyAt is when the debounce window ends.
	ReadyAt      time.Time `json:"ready_at"`
	DeliveredVia string    `json:"delivered_via,omitempty"`
	DeliveredAt  time.Time `json:"delivered_at"`
	SessionURL   string    `json:"session_url,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Session is an agent session seen by upstreamr.
type Session struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	AgentID     string    `json:"agent_id"`
	Kind        string    `json:"kind"`
	ExternalURL string    `json:"external_url"`
	LastSeen    time.Time `json:"last_seen"`
	CreatedAt   time.Time `json:"created_at"`
}

// Lease prevents two sessions from working on one item.
type Lease struct {
	WorkspaceID string    `json:"workspace_id"`
	ItemID      string    `json:"item_id"`
	AgentID     string    `json:"agent_id"`
	SessionID   string    `json:"session_id"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// Note is a dossier entry.
type Note struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	ItemID      string    `json:"item_id"`
	Author      string    `json:"author"`
	Kind        string    `json:"kind"` // intent | decision | note
	Body        string    `json:"body"`
	CreatedAt   time.Time `json:"created_at"`
}

// Deployment records which SHA an environment runs.
type Deployment struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	TargetID    string    `json:"target_id"`
	Environment string    `json:"environment"`
	SHA         string    `json:"sha"`
	Source      string    `json:"source"`
	ObservedAt  time.Time `json:"observed_at"`
}

// Build is one L3 integration build.
type Build struct {
	ID          string       `json:"id"`
	WorkspaceID string       `json:"workspace_id"`
	TargetID    string       `json:"target_id"`
	Seq         int          `json:"seq"`
	BaseSHA     string       `json:"base_sha"`
	ResultSHA   string       `json:"result_sha"`
	Included    []BuildEntry `json:"included"`
	Skipped     []BuildEntry `json:"skipped"`
	Status      string       `json:"status"` // candidate | promoted | failed | superseded
	Log         string       `json:"log"`
	CreatedAt   time.Time    `json:"created_at"`
	PromotedAt  time.Time    `json:"promoted_at"`
}

// BuildEntry is one change in a build.
type BuildEntry struct {
	ChangeID string `json:"change_id"`
	HeadSHA  string `json:"head_sha"`
	Reason   string `json:"reason,omitempty"`
}

// Event is an immutable intake or audit event.
type Event struct {
	Seq         int64           `json:"seq"`
	WorkspaceID string          `json:"workspace_id"`
	Source      string          `json:"source"`
	Type        string          `json:"type"`
	ItemID      string          `json:"item_id,omitempty"`
	DedupKey    string          `json:"-"`
	Payload     json.RawMessage `json:"payload"`
	ReceivedAt  time.Time       `json:"received_at"`
}

// Pause suspends inbox checks (vacation, focus time).
type Pause struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Start       time.Time `json:"start"`
	End         time.Time `json:"end"`
	Note        string    `json:"note"`
	// DailyDigest lets pull checks return items once a day during the pause.
	DailyDigest bool `json:"daily_digest"`
	// AgentsKeepGoing lets agents keep working on green actions.
	AgentsKeepGoing bool `json:"agents_keep_going"`
	// AwayNotice enables the public auto-reply to upstream maintainers.
	AwayNotice       bool      `json:"away_notice"`
	AwayTemplate     string    `json:"away_template,omitempty"`
	AwayTemplateHash string    `json:"away_template_hash,omitempty"`
	AwayApprovedBy   string    `json:"away_approved_by,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
}

// Active reports whether the pause covers t.
func (p Pause) Active(t time.Time) bool { return !t.Before(p.Start) && t.Before(p.End) }

// OAuthClient is a dynamically registered MCP OAuth client.
type OAuthClient struct {
	ID           string    `json:"id"`
	WorkspaceID  string    `json:"workspace_id"`
	Name         string    `json:"name"`
	RedirectURIs []string  `json:"redirect_uris"`
	CreatedAt    time.Time `json:"created_at"`
}

// OAuthCode is a pending authorization code.
type OAuthCode struct {
	CodeHash    string    `json:"-"`
	WorkspaceID string    `json:"workspace_id"`
	ClientID    string    `json:"client_id"`
	AgentID     string    `json:"agent_id"`
	RedirectURI string    `json:"redirect_uri"`
	Challenge   string    `json:"challenge"`
	Scopes      []string  `json:"scopes"`
	Resource    string    `json:"resource"`
	ExpiresAt   time.Time `json:"expires_at"`
}

// WebSession is a logged-in dashboard session.
type WebSession struct {
	ID        string    `json:"-"` // hash of the cookie value
	UserID    string    `json:"user_id"`
	Device    string    `json:"device"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// SyncState stores ETags and cursors for polling.
type SyncState struct {
	Key       string    `json:"key"`
	ETag      string    `json:"etag"`
	Modified  string    `json:"modified"`
	Cursor    string    `json:"cursor"`
	UpdatedAt time.Time `json:"updated_at"`
}
