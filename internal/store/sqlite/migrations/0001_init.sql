-- upstreamr initial schema. Times are unix nanoseconds (0 = unset).
-- JSON columns are TEXT. Every row carries workspace_id where it belongs to a tenant.

CREATE TABLE workspaces (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  settings TEXT NOT NULL DEFAULT '{}',
  created_at INTEGER NOT NULL
);

CREATE TABLE users (
  id TEXT PRIMARY KEY,
  forge TEXT NOT NULL,
  forge_id INTEGER NOT NULL,
  login TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  avatar_url TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  UNIQUE (forge, forge_id)
);

CREATE TABLE members (
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  role TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (workspace_id, user_id)
);

CREATE TABLE forge_tokens (
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  forge TEXT NOT NULL,
  scopes TEXT NOT NULL DEFAULT '',
  ciphertext BLOB NOT NULL,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (user_id, forge)
);

CREATE TABLE web_sessions (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  device TEXT NOT NULL DEFAULT '',
  expires_at INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE repos (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  forge TEXT NOT NULL,
  forge_repo_id INTEGER NOT NULL,
  full_name TEXT NOT NULL,
  role TEXT NOT NULL,
  upstream_repo_id TEXT NOT NULL DEFAULT '',
  default_branch TEXT NOT NULL DEFAULT '',
  clone_url TEXT NOT NULL DEFAULT '',
  html_url TEXT NOT NULL DEFAULT '',
  last_synced_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  UNIQUE (workspace_id, forge, forge_repo_id)
);

CREATE TABLE repo_names (
  repo_id TEXT NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  full_name TEXT NOT NULL,
  valid_from INTEGER NOT NULL,
  valid_to INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX repo_names_name ON repo_names(full_name);

CREATE TABLE integration_targets (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  repo_id TEXT NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  branch TEXT NOT NULL,
  base_ref TEXT NOT NULL,
  environment TEXT NOT NULL DEFAULT '',
  build_mode TEXT NOT NULL DEFAULT 'merge',
  reconcile INTEGER NOT NULL DEFAULT 0,
  desired_set TEXT NOT NULL DEFAULT '[]',
  desired_version INTEGER NOT NULL DEFAULT 0,
  head_sha TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  UNIQUE (repo_id, branch)
);

CREATE TABLE items (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  title TEXT NOT NULL,
  category TEXT NOT NULL DEFAULT '',
  intent TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  owner_agent_id TEXT NOT NULL DEFAULT '',
  conditions TEXT NOT NULL DEFAULT '{}',
  stage TEXT NOT NULL DEFAULT '',
  stage_since INTEGER NOT NULL DEFAULT 0,
  current_revision_id TEXT NOT NULL DEFAULT '',
  archived INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX items_ws ON items(workspace_id, updated_at);

CREATE TABLE item_links (
  workspace_id TEXT NOT NULL,
  from_item TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  to_item TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  kind TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (from_item, to_item, kind)
);

CREATE TABLE landings (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  repo_id TEXT NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  number INTEGER NOT NULL,
  kind TEXT NOT NULL,
  side TEXT NOT NULL,
  role TEXT NOT NULL DEFAULT 'whole',
  state TEXT NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  author TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '',
  head_repo TEXT NOT NULL DEFAULT '',
  head_ref TEXT NOT NULL DEFAULT '',
  head_sha TEXT NOT NULL DEFAULT '',
  base_ref TEXT NOT NULL DEFAULT '',
  merge_sha TEXT NOT NULL DEFAULT '',
  review_state TEXT NOT NULL DEFAULT '',
  ci_state TEXT NOT NULL DEFAULT '',
  state_reason TEXT NOT NULL DEFAULT '',
  confirmed INTEGER NOT NULL DEFAULT 1,
  link_evidence TEXT NOT NULL DEFAULT '',
  forge_created_at INTEGER NOT NULL DEFAULT 0,
  forge_updated_at INTEGER NOT NULL DEFAULT 0,
  forge_closed_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  UNIQUE (repo_id, number)
);
CREATE INDEX landings_item ON landings(item_id);
CREATE INDEX landings_head ON landings(workspace_id, head_repo, head_ref);

CREATE TABLE landing_heads (
  landing_id TEXT NOT NULL REFERENCES landings(id) ON DELETE CASCADE,
  sha TEXT NOT NULL,
  observed_at INTEGER NOT NULL,
  cause TEXT NOT NULL,
  PRIMARY KEY (landing_id, sha)
);

CREATE TABLE revisions (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  change_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  landing_id TEXT NOT NULL DEFAULT '',
  head_sha TEXT NOT NULL,
  base_sha TEXT NOT NULL DEFAULT '',
  commit_shas TEXT NOT NULL DEFAULT '[]',
  patch_ids TEXT NOT NULL DEFAULT '[]',
  combined_patch_id TEXT NOT NULL DEFAULT '',
  rebase_of TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  UNIQUE (change_id, seq)
);

CREATE TABLE commit_index (
  network TEXT NOT NULL,
  sha TEXT NOT NULL,
  patch_id TEXT NOT NULL DEFAULT '',
  file_patch_ids TEXT NOT NULL DEFAULT '{}',
  subject TEXT NOT NULL DEFAULT '',
  authored_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (network, sha)
);
CREATE INDEX commit_index_patch ON commit_index(network, patch_id);

CREATE TABLE feedback_items (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  landing_id TEXT NOT NULL DEFAULT '',
  source_kind TEXT NOT NULL,
  source_id TEXT NOT NULL,
  author TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '',
  path TEXT NOT NULL DEFAULT '',
  line INTEGER NOT NULL DEFAULT 0,
  state TEXT NOT NULL,
  addressed_in_revision TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE (workspace_id, source_kind, source_id)
);
CREATE INDEX feedback_item ON feedback_items(item_id, state);

CREATE TABLE actions (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  item_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  tier TEXT NOT NULL,
  payload TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  status TEXT NOT NULL,
  requested_by TEXT NOT NULL,
  approval_id TEXT NOT NULL DEFAULT '',
  note TEXT NOT NULL DEFAULT '',
  result_url TEXT NOT NULL DEFAULT '',
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX actions_ws ON actions(workspace_id, status);
CREATE INDEX actions_item ON actions(item_id);

CREATE TABLE approvals (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  device TEXT NOT NULL DEFAULT '',
  decision TEXT NOT NULL,
  action_ids TEXT NOT NULL DEFAULT '[]',
  hashes TEXT NOT NULL DEFAULT '[]',
  decided_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);

CREATE TABLE agents (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  client_kind TEXT NOT NULL,
  delivery TEXT NOT NULL DEFAULT 'none',
  routine_id TEXT NOT NULL DEFAULT '',
  routine_token BLOB,
  schedule TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE tokens (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  name TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  hash TEXT NOT NULL UNIQUE,
  scopes TEXT NOT NULL DEFAULT '[]',
  item_filter TEXT NOT NULL DEFAULT '[]',
  client_id TEXT NOT NULL DEFAULT '',
  expires_at INTEGER NOT NULL DEFAULT 0,
  last_used_at INTEGER NOT NULL DEFAULT 0,
  revoked_at INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);

CREATE TABLE work_items (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  item_id TEXT NOT NULL DEFAULT '',
  reason TEXT NOT NULL,
  details TEXT NOT NULL DEFAULT '[]',
  urgent INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL,
  ready_at INTEGER NOT NULL,
  delivered_via TEXT NOT NULL DEFAULT '',
  delivered_at INTEGER NOT NULL DEFAULT 0,
  session_url TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX work_agent ON work_items(agent_id, status, ready_at);

CREATE TABLE sessions (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
  kind TEXT NOT NULL DEFAULT '',
  external_url TEXT NOT NULL DEFAULT '',
  last_seen INTEGER NOT NULL,
  created_at INTEGER NOT NULL
);

CREATE TABLE leases (
  item_id TEXT PRIMARY KEY REFERENCES items(id) ON DELETE CASCADE,
  workspace_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  session_id TEXT NOT NULL DEFAULT '',
  expires_at INTEGER NOT NULL
);

CREATE TABLE notes (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
  author TEXT NOT NULL,
  kind TEXT NOT NULL,
  body TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX notes_item ON notes(item_id);

CREATE TABLE deployments (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  target_id TEXT NOT NULL DEFAULT '',
  environment TEXT NOT NULL,
  sha TEXT NOT NULL,
  source TEXT NOT NULL DEFAULT '',
  observed_at INTEGER NOT NULL
);
CREATE INDEX deployments_env ON deployments(workspace_id, environment, observed_at);

CREATE TABLE builds (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  target_id TEXT NOT NULL REFERENCES integration_targets(id) ON DELETE CASCADE,
  seq INTEGER NOT NULL,
  base_sha TEXT NOT NULL DEFAULT '',
  result_sha TEXT NOT NULL DEFAULT '',
  included TEXT NOT NULL DEFAULT '[]',
  skipped TEXT NOT NULL DEFAULT '[]',
  status TEXT NOT NULL,
  log TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  promoted_at INTEGER NOT NULL DEFAULT 0,
  UNIQUE (target_id, seq)
);
CREATE INDEX builds_sha ON builds(workspace_id, result_sha);

CREATE TABLE events (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  workspace_id TEXT NOT NULL,
  source TEXT NOT NULL,
  type TEXT NOT NULL,
  item_id TEXT NOT NULL DEFAULT '',
  dedup_key TEXT,
  payload TEXT NOT NULL DEFAULT '{}',
  received_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX events_dedup ON events(dedup_key) WHERE dedup_key IS NOT NULL;
CREATE INDEX events_item ON events(item_id, seq);

CREATE TABLE pauses (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  start_at INTEGER NOT NULL,
  end_at INTEGER NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  daily_digest INTEGER NOT NULL DEFAULT 0,
  agents_keep_going INTEGER NOT NULL DEFAULT 0,
  away_notice INTEGER NOT NULL DEFAULT 0,
  away_template TEXT NOT NULL DEFAULT '',
  away_template_hash TEXT NOT NULL DEFAULT '',
  away_approved_by TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);

CREATE TABLE oauth_clients (
  id TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  name TEXT NOT NULL DEFAULT '',
  redirect_uris TEXT NOT NULL DEFAULT '[]',
  created_at INTEGER NOT NULL
);

CREATE TABLE oauth_codes (
  code_hash TEXT PRIMARY KEY,
  workspace_id TEXT NOT NULL,
  client_id TEXT NOT NULL,
  agent_id TEXT NOT NULL,
  redirect_uri TEXT NOT NULL,
  challenge TEXT NOT NULL,
  scopes TEXT NOT NULL DEFAULT '[]',
  resource TEXT NOT NULL DEFAULT '',
  expires_at INTEGER NOT NULL
);

CREATE TABLE sync_state (
  key TEXT PRIMARY KEY,
  etag TEXT NOT NULL DEFAULT '',
  modified TEXT NOT NULL DEFAULT '',
  cursor TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL
);
