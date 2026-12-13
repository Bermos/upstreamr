# upstreamr: design

Status: draft for review · 2026-12-13

upstreamr tracks changes that AI agents write across forks, an integration branch that production deploys from, and the upstream projects those changes are meant for. It shows the developer what is waiting for them, and it relays work between agents and upstream so the developer stops being the message bus.

This document covers architecture, data model, identity, event intake, approvals, agent integration and a capability roadmap. It is a design, not an implementation plan. Section 17 lists the questions that still need an answer.

---

## 1. Decisions at a glance

| # | Question | Recommendation |
|---|----------|----------------|
| 1 | Where does it run? | One Go binary with the Vue dashboard and SQLite embedded. **Self-hosted first** (container or Helm chart, behind SSO, reachable from a phone). The same binary runs on `localhost` for development. Every row carries a workspace id, so SaaS is a later deployment choice, not a rewrite. |
| 2 | Scope | **Many-to-many.** A *workspace* holds any number of repos (forks and upstreams on any forge), agent sessions and changes. A change can span several repos and be worked on by several sessions over its life. |
| 3 | Claude integration | A **remote MCP server** (Streamable HTTP) on the same binary. Each agent gets its own scoped token. Agents read dossiers and *request* actions. They never hold the upstream credential. |
| 4 | Waking agents | Don't try to wake *the* session that wrote the code. Put context in the change's dossier and wake *a* session. Default: fire a Claude Code **scheduled task through its API trigger**, which starts a fresh cloud session that loads the dossier over MCP. Optional adapters: a **channel** for long-running local sessions, and a comment on the fork PR for sessions that already watch it. See section 11. |
| 5 | Identity | Private and service-side only. Nothing goes into commits or public text. A change is linked to PRs/MRs, the full history of head SHAs, and `git patch-id` values (per commit, per file and for the combined diff). Repos are keyed by forge id, so renames don't break links. |
| 6 | Event intake | Forks: a **GitHub App** (or GitLab project hooks) delivers webhooks. Upstream: the developer's token polls the **notifications API** with `If-Modified-Since` (a 304 doesn't count against the rate limit), then fetches only the PRs that changed, with ETags. Notification email is an optional doorbell. No GitHub Actions. |
| 7 | Approvals | Three **tiers** by audience and reversibility. Outward (red) actions are always approved by the developer, in **batches**, and each approval is bound to a **hash of the exact content**. A per-upstream **disclosure profile** enforces ASF-style AI disclosure. |
| 8 | Roadmap | L1 Observe → L2 Relay → **L3 Reconcile** (integration is *rebuilt* from a declared set of changes, so drift can't happen) → L4 Insight → L5 Autopilot. |

---

## 2. Problem and goals

The problem brief (Dec 13, 2026) describes one developer with many parallel AI threads. They produced about 40 changes in four days across three forks of Apache DevLake (code, website, Helm chart). The developer lost the overview, `integration` drifted silently, every review had to be copied by hand between Apache and the AI thread, and a review that arrived days later had no thread to go to. The fork-only GitHub Actions that exist today (a tracker issue and an upstream bridge) helped. They are still fork-bound, they poll every 15 minutes, they need hand-written identity overrides, and they rely on dummy "do not merge" PRs to wake agents.

**Goals**

- One view of every change: where it is in review, whether it is in `integration`, whether it is deployed, and where it stands upstream.
- Drift is impossible (L3) or at least detected within minutes (L1).
- Upstream reviews and CI reach an agent without the developer copying anything and without dummy PRs.
- Outward actions are approved safely in batches from a phone.
- No per-project code. A new fork-and-upstream setup, or a plain single-repo team, is configuration.
- Nothing about tracking leaks into commits or anything public.

**Non-goals**

- Replacing GitHub or GitLab review. upstreamr links to them and doesn't re-implement them.
- Running CI. It reads CI results.
- Deploying. It reads which SHA is deployed, and the deploy pipeline stays as it is.
- Hosting agents. Agents run wherever they run (Claude Code cloud, local CLI, other tools) and talk to upstreamr over MCP.

---

## 3. Core concepts

The unit is a **Change**, not a PR. A PR or MR is one *landing* of a change in one repo.

| Concept | Meaning |
|---------|---------|
| **Workspace** | The tenant boundary. Holds repos, integration targets, changes, agents, policies and members. A developer normally has one. |
| **Repo** | A repository on a forge (GitHub, GitLab), keyed by the forge's immutable id. It has a role (`upstream` or `fork`), and a fork links to its upstream. |
| **Integration target** | A branch on a fork that production deploys from (`integration`), its base (`upstream/main`), and the environment it deploys to. |
| **Change** | A logical unit of intent ("fix GitLab pagination when …"). It owns a dossier and has one or more landings, possibly across several repos. |
| **Landing** | A PR/MR that carries all or part of a change: a fork PR, an upstream PR, or several upstream PRs after a split. |
| **Revision** | A snapshot of the change's content: an ordered list of commits plus patch-ids. A rebase makes a new revision whose content is the same. An edit makes one whose content differs. |
| **Feedback item** | Something that needs a response: an upstream review comment, a requested change, a failed check, a question. It has a state (`open`, `addressed`, `wontfix`) and is linked to the revision that addressed it. |
| **Action** | Anything upstreamr does to the outside world on someone's behalf: open an upstream PR, post a comment, rebuild `integration`. It has a tier, an exact payload, a content hash and an approval state. |
| **Dossier** | The durable context of a change: intent, decision log, links, landings, open feedback and pending actions. Any agent can pick a change up from its dossier, so it doesn't matter whether the original thread still exists. |
| **Agent / session** | An agent identity (token) and the sessions seen using it, with links back to them. A session can *claim* a change through a lease. |

### Change status as conditions

A change moves along several axes at once, so it gets Kubernetes-style status conditions rather than one linear state:

| Condition | True when |
|-----------|-----------|
| `ForkApproved` | Every fork landing is approved. |
| `Integrated` | The change's current revision is contained in the integration target (see section 7). |
| `Deployed` | It is contained in the SHA that production currently runs. |
| `UpstreamOpen` / `UpstreamMerged` / `UpstreamClosed` | The state of the upstream landing(s), aggregated over a split. |
| `Drifted` | The integrated content differs from the current revision, or it is approved but not integrated. |
| `Conflicted` | The change no longer applies to its base (L3). |
| `NeedsYou` | At least one pending red action or human-only feedback item. |
| `Dropped` | Upstream merged it and it has been removed from the carry stack, or it was abandoned. |

The dashboard lanes are views over these conditions: review → integrated → deployed → upstream → dropped.

---

## 4. Where it runs, and scope

### Options considered

| Option | For | Against |
|--------|-----|---------|
| Local service, `localhost` start page | No hosting, no trust problem | Breaks "nothing depends on my laptop". No phone access. Webhooks can't reach it. |
| **Self-hosted per developer or team** | Phone access, always on, the developer holds their own tokens, fits next to DevLake on the same cluster | Needs an ingress for webhooks (or a polling fallback) |
| SaaS | Zero setup for new users | Holds other developers' upstream tokens, which is a heavy trust and security burden before the product is proven. Needs billing and abuse handling. |

**Recommendation: self-hosted first, from one binary.**

```
upstreamr serve   --config upstreamr.yaml   # API + MCP + dashboard + workers
upstreamr channel --server https://…         # optional stdio MCP channel shim (section 11)
upstreamr migrate | backup | doctor
```

- The Vue app is built with Vite and embedded with `go:embed`. SQLite (CGO-free, for example `modernc.org/sqlite`) holds all state in one file, and backups are a file copy or `VACUUM INTO`.
- Packaged as a container image and a small Helm chart. Auth is OIDC against the developer's SSO, plus passkeys for a solo install.
- Local mode is the same binary with webhooks off and polling on.
- **SaaS-ready, not SaaS:** every table carries `workspace_id`, secrets are encrypted per workspace, and the store sits behind an interface so Postgres can be added later. Nothing else changes.

**Webhook reachability.** A self-hosted instance behind a firewall can still receive webhooks through any tunnel (Cloudflare Tunnel, Tailscale Funnel, an ingress). Without one, it falls back to polling the forks with ETags. This works, but is slower.

### Scope: many-to-many

```
Workspace ─┬─ Repos (upstream ⇄ fork links, any forge)
           ├─ Integration targets (fork branch → environment)
           ├─ Changes ── Landings (fork PRs, upstream PRs, in any repo)
           ├─ Agents ── Sessions ── leases on Changes
           └─ Members, policies, disclosure profiles
```

- A change that touches code, Helm chart and website is **one** change with landings in up to six repos.
- An agent token is scoped to a workspace (and optionally to specific changes). Any number of sessions can use it.
- Tying upstreamr to one repo or one Claude project would rebuild today's fragmentation, so neither is a scope boundary.
- A single-repo team is the degenerate case: fork = upstream, integration = `main`, and the upstream tier is just "merge".

### Configuration

Configuration lives in the service and is editable in the UI. It can be exported as YAML for review. It **never** lives in the tracked repos.

```yaml
workspace: devlake
repos:
  - { id: gh:apache/devlake,            role: upstream, disclosure: asf }
  - { id: gh:Bermos/devlake,            role: fork, upstream: gh:apache/devlake }
  - { id: gh:apache/devlake-helm-chart, role: upstream, disclosure: asf }
  - { id: gh:Bermos/devlake-helm-chart, role: fork, upstream: gh:apache/devlake-helm-chart }
integration:
  - repo: gh:Bermos/devlake
    branch: integration
    base: upstream/main
    environment: prod
    build: merge            # merge | replay (section 9)
categories:                 # derived from conventional-commit scopes, no per-project code
  - { match: '^(fix|feat)\((gitlab|github|jira)\)', category: '$2 plugin' }
  - { match: '^docs',                               category: docs }
policies:
  amber.integration.autoApprove: { requireForkApproval: true, requireGreenCI: true }
```

(The `repos.id` values are illustrative.)

---

## 5. Architecture

```
                 ┌───────────────────────── upstreamr (one Go binary) ─────────────────────────┐
 GitHub App  ──▶ │ intake/webhook ─┐                                                           │
 GitLab hooks──▶ │                 ├─▶ event log ─▶ linker ─▶ ledger (changes, landings, …)   │
 notif. poller ▶ │ intake/poll ────┤                  │            │                          │
 email doorbell▶ │ intake/email ───┘                  ▼            ▼                          │
 deploy hook ──▶ │ intake/deploy              gitcache (bare mirrors,    reconciler (L3)       │
                 │                            patch-id, range-diff)      drift detector (L1)   │
                 │                                                                              │
                 │ actions: queue ─▶ approvals ─▶ executor (holds upstream token) ─▶ forges     │
                 │ wake: dispatcher ─▶ adapters (routine fire | channel | fork comment | none) │
                 │                                                                              │
                 │ api: REST+SSE for dashboard │ mcp: Streamable HTTP for agents │ web push    │
                 └──────────────────────────────────────────────────────────────────────────────┘
                         ▲ Vue PWA (embedded)          ▲ Claude Code / other MCP clients
```

**Go packages (sketch):** `forge` (GitHub and GitLab behind one interface), `intake`, `eventlog`, `ledger`, `identity` (patch-id and linking), `gitcache`, `reconcile`, `actions`, `approval`, `executor`, `wake`, `mcp`, `api`, `web` (embed), `store` (SQLite, Postgres later), `secrets`.

**Principles**

- **Event-sourced core.** Every intake produces an immutable event. The ledger is a projection, so it can be rebuilt after a bug fix in the linker. The append-only log is also the audit trail for approvals.
- **Level-triggered workers.** Like a Kubernetes controller, workers reconcile *observed* state against *desired* state on every event and on a slow resync. A missed webhook delays a reaction but never loses it.
- **Use the git CLI for git work.** `patch-id --stable`, `range-diff`, `merge-tree --write-tree` and `replay` are the reference implementations, and they work on bare repos without a worktree. `go-git` lacks parity for these. `gitcache` keeps one bare mirror per repo network, with fork and upstream as remotes of the same object store.
- **One credential boundary.** Only `executor` can read the upstream token. API, MCP and workers never see it.

---

## 6. Data model

SQLite, one schema, `workspace_id` on every row. This list is abridged.

| Table | Key columns |
|-------|-------------|
| `workspaces` | id, name, settings |
| `members` | workspace_id, user_id, role |
| `repos` | id, forge, forge_repo_id (immutable), current_full_name, role, upstream_repo_id, disclosure_profile |
| `repo_names` | repo_id, full_name, valid_from, valid_to (rename history) |
| `integration_targets` | repo_id, branch, base_ref, environment, build_mode, desired_set_version |
| `changes` | id (ULID), title, category, intent, created_by, conditions (json), current_revision_id |
| `landings` | id, change_id, repo_id, number, kind (`fork`/`upstream`), role (`whole`/`part`), state, head_repo, head_ref, base_ref |
| `landing_heads` | landing_id, sha, observed_at, cause (`opened`/`push`/`force_push`/`poll`) |
| `revisions` | id, change_id, seq, base_sha, commit_shas (json), combined_patch_id, rebase_of (nullable) |
| `commit_index` | repo_network, sha, patch_id, file_patch_ids (json), subject, authored_at |
| `feedback_items` | id, landing_id, source_kind, source_id, author, body_excerpt, url, state, addressed_in_revision |
| `actions` | id, change_id, kind, tier, payload (canonical json), content_hash, status, requested_by, approval_id, result |
| `approvals` | id, user_id, device, decided_at, decision, item_hashes (json), expires_at |
| `agents` / `tokens` | agent_id, name, token_hash, scopes, change_filter |
| `sessions` | id, agent_id, kind, external_url, last_seen |
| `leases` | change_id, session_id, expires_at |
| `notes` | change_id, author (human/agent), kind (`intent`/`decision`/`note`), body |
| `deployments` | target_id, environment, sha, observed_at |
| `events` | seq, workspace_id, source, type, payload, received_at |

---

## 7. Identity and matching

Constraint: **no Change-Id trailer or any other marker in commits, PR bodies or anything public.** All identity is inferred and stored service-side.

### 7.1 Evidence, strongest first

1. **Landing links.** The fork PR → change link is created when an agent registers the PR over MCP, or automatically when a fork PR opens (one new change per PR, until linked otherwise). An upstream PR opened *through* upstreamr is linked at creation. One opened by hand is matched by head repo and ref, then by patch-id.
2. **Head SHA history.** Every SHA a landing's head ever had, from `pull_request.synchronize` webhooks and the timeline's `head_ref_force_pushed` events. A commit that disappeared in a force-push is still attributable.
3. **Patch-ids** (`git patch-id --stable`), computed and indexed for every commit in every watched repo network:
   - **Per commit.** Survives rebase and cherry-pick, because the SHA changes and the patch-id doesn't.
   - **Per file.** Survives splits, where each upstream PR carries a subset of files.
   - **Combined diff** of the whole revision. Matches squash merges.
4. **Upstream squash subject `(#1234)`.** It links an upstream commit to an upstream PR, and from there to the change.

Repos are keyed by forge id (GitHub repo id, GitLab project id), and `repo_names` keeps the history, so `incubator-devlake` → `devlake` breaks nothing.

### 7.2 Cases

| Situation | How it is matched |
|-----------|-------------------|
| Rebase or force-push | New head SHA is recorded. Patch-ids are equal, so it is a new revision with `rebase_of` set and the content is marked unchanged. Patch-ids differ, so it is a new content revision, and the dashboard shows a `range-diff` against the previous one. |
| Upstream merged into the change branch | The change's own content is the diff from the merge-base with upstream, computed with first-parent and excluding merge commits. A `merge-tree` replay onto the current upstream gives the canonical form. Upstream commits are never attributed to the change. |
| Cherry-pick onto another branch | Per-commit patch-id equality. |
| Upstream squash-merge | Upstream PR state `merged` plus `(#N)` in the subject. If the combined patch-id equals the last revision's, the result is `UpstreamMerged` (exact). Otherwise it is `UpstreamMerged` (modified), because the maintainer edited it, and a range-diff is attached for the reconciler to decide what to drop. |
| Split (one fork PR → N upstream PRs) | Declared by an agent with `declare_split`, or *suggested* by upstreamr when per-file patch-ids of several upstream PRs together cover the change. Each upstream landing gets `role: part`. The change counts as upstream-merged when all parts are merged. |
| Fold (N fork PRs → 1 upstream PR) | `declare_merge`: the changes are linked as `superseded_by` a new change. |
| A fork PR closed and reopened as a new PR | Same head ref or the same patch-ids, so it is offered as a link and not created as a new change. |
| Branch updated after merging into `integration` | `Drifted`: the integrated content (patch-ids found in `integration`) differs from the current revision. This was the website drift in the brief. |

### 7.3 "Is it in integration?"

For the current revision, a change counts as `Integrated` when every commit's patch-id (or, as a fallback, every file patch-id) appears among the commits reachable from the integration target since its merge-base with the base ref. It is reported per commit, so "3 of 4 commits integrated" is visible, not just a boolean. This replaces head-branch matching and the hand-written overrides.

### 7.4 Ambiguity

Patch-id collisions are rare but possible (identical one-line fixes, reverts). The linker never auto-merges two changes on patch-id alone. It proposes the link and records it in the event log. A human or an agent confirms it with `link_landing`, and the confirmation is remembered.

---

## 8. Event intake

### 8.1 Forks (repos the developer owns): webhooks

- A **GitHub App** is installed on the forks only. It subscribes to `pull_request`, `pull_request_review`, `pull_request_review_comment`, `issue_comment`, `push`, `check_suite`, `check_run`, `workflow_run` and `repository` (for renames).
- **GitLab:** project or group webhooks for merge request, push, pipeline, note and job events.
- Webhooks are verified (HMAC), deduplicated by delivery id, and written to the event log before any processing.
- **Resync:** a slow sweep (for example every 30 minutes) with conditional requests catches anything missed while the instance was down.

### 8.2 Upstream (repos the developer does not own): their token

The Apache organisation will never install the App, so upstream is read and written with the **developer's own credential**, stored encrypted and readable only by `executor` and the poller.

- **Credential type.** GitHub fine-grained PATs **cannot write** to public repositories where the user isn't a member. They are read-only there, so they can't open PRs or comment on `apache/*`. A **classic PAT with `public_repo`**, or an OAuth App token with the same scope, is needed. A GitHub App user token isn't enough either, because it is limited to repos where the App is installed. Prefer an OAuth App sign-in flow over a pasted PAT, so the token can be revoked and its scope is visible.
- **Doorbell: notifications API.** `GET /notifications` with `If-Modified-Since`. A `304 Not Modified` doesn't count against the primary rate limit, and the poll respects the `X-Poll-Interval` header (usually 60 s). Notifications arrive for PRs the developer authored, was mentioned in or is subscribed to, which covers every upstream PR they open.
- **Fetch: conditional requests.** For each thread that changed, upstreamr fetches the PR, reviews, comments and check runs with `If-None-Match` ETags, so unchanged resources cost nothing. Watched upstream PRs that are open also get a low-frequency ETag sweep as a safety net.
- **Optional doorbell: email.** GitHub already emails the developer about their own PRs (`X-GitHub-Reason`, `Message-ID` naming the PR). An IMAP folder or inbound-SMTP hook can trigger an immediate fetch. The email is never the source of truth. It only shortens latency from about 60 s to a few seconds, and it is safe to omit.
- **GitLab upstreams:** the Todos API and the user Events API serve as the doorbell, followed by conditional requests on the MR, its notes and its pipelines.

### 8.3 Upstream CI and flaky tests

Check runs and statuses on the upstream PR's head SHA are recorded per test where logs allow it (JUnit artifacts or log parsing). This builds the flake history that L4 uses (section 14).

### 8.4 Deployment state

`Deployed` needs to know which SHA production runs. Three equivalent options:

- a `POST /api/deployments` hook from the deploy pipeline or Argo CD notification,
- reading the image tag or annotation that the DevLake Helm release carries,
- GitHub Deployments API events on the fork.

The integration build (L3) tags every candidate, so a deployed SHA always resolves to a known set of changes.

---

## 9. Integration branch

### L1/L2: observe

`integration` stays hand-merged. upstreamr computes, per change, whether it is integrated (section 7.3) and raises `Drifted` for:

- approved but not integrated,
- integrated, but the branch has moved since,
- integrated content that differs from what is deployed.

### L3: reconcile (desired state → derived branch)

The developer, or a policy, declares the **desired set** for each integration target: an ordered list of `(change, revision)`. The reconciler *derives* the branch:

1. Start from `base_ref` (current `upstream/main`).
2. Drop every change that is `UpstreamMerged` (exact). Its content is already in the base. A change merged with modifications is shown for confirmation.
3. Apply each remaining change in order:
   - **`build: merge` (default).** Merge each change's head onto the accumulating tree with `git merge-tree --write-tree`. Commit SHAs stay identical to the fork PRs, so attribution is trivial and reviewers recognise the commits.
   - **`build: replay`.** `git replay` the change's commits onto the result, for a linear history like the OpenShift carry stack or a Debian patch queue.
4. A conflict marks that change `Conflicted`. It is skipped, the build continues without it, and an agent is woken to rebase it.
5. The candidate is written to `refs/heads/integration-next` on the fork and fork CI runs on it.
6. On green CI and approval (amber tier, auto-approvable by policy), `integration` moves to the candidate. The previous tip is tagged `integration/<build-n>` so rolling back is one ref move.

Drift can't happen in this model, because the branch is a function of (base, desired set). The carry stack shrinks as upstream accepts changes. "Is X deployed?" becomes a lookup: deployed SHA → build → set.

Migration: the first L3 build is compared tree-for-tree with today's hand-merged `integration`. Any difference is shown before the switch.

---

## 10. Approval model

### 10.1 Tiers

| Tier | Audience and reversibility | Examples | Who decides |
|------|-----------------------------|----------|-------------|
| **Green** | Private to the fork, reversible | Push to a fork branch, open or update a fork PR, comment on a fork PR, add notes | The agent, alone. These usually happen with the agent's own fork access and not through upstreamr. |
| **Amber** | Affects your production, reversible | Include or exclude a change in the desired set, promote `integration-next` → `integration` | Policy. Auto-approved when the fork PR is approved and CI is green, otherwise a card. Always revertible with one tap. |
| **Red** | Public, speaks for you, not reversible | Open an upstream PR, comment, reply to a review, edit an upstream PR body, close an upstream PR | **Always the developer.** Batched and bound to content. |

### 10.2 Content-bound batch approval

- Each action has a **canonical payload**: target repo id, endpoint kind, PR number or head SHA, title, body, inline-comment positions. Its `content_hash` is SHA-256 over the canonical JSON.
- The dashboard's *Waiting for you* view groups pending red actions into a **batch** ("7 outward actions on 4 changes"). Each item shows a rendered preview and, for code, the exact head SHA.
- Approving a batch writes one `approvals` row listing every approved hash, with the user, device and expiry.
- `executor` **recomputes the hash just before sending** and refuses on mismatch. An agent that edits an action after approval invalidates it. A push to the head branch after approval invalidates an "open PR at SHA X" action.
- Items can be approved, rejected, or sent back with a note, which becomes a feedback item for the agent.
- Approvals expire (default 24 h), so a stale tap doesn't fire tomorrow.

### 10.3 Disclosure profiles

Every upstream repo has a disclosure profile, which is checked (linted) before an action can enter the approval queue.

- **`asf` profile.** The [ASF Generative Tooling Guidance](https://apache.org/legal/generative-tooling.html) recommends a `Generated-by: <tool> <version>` (or `Co-authored-by:`) token in the commit message. It requires that published AI-generated text is either reviewed before publishing or clearly labelled. In upstreamr every red action is reviewed by the developer, and the profile also adds a short disclosure line to upstream PR bodies.
- **Disclosure is not tracking.** The constraint is that no *tracking* identifiers go into public artifacts. A disclosure token is a policy statement that the upstream project asks for, and it carries no upstreamr id. Whether the `Generated-by:` commit trailer is used is a per-profile switch. It defaults to on for `asf`, because that is the ASF's recommendation (see open question 2 in section 17).
- Other profiles: `none`, `pr-body-only`, or custom templates.

---

## 11. Waking an agent when something lands

### 11.1 What exists today (checked December 2026)

| Mechanism | What it does | Limits |
|-----------|--------------|--------|
| **Standard MCP server** | The agent calls tools when *it* decides to | Pull only. It can't push into a session. |
| **Claude Code channels** ([docs](https://code.claude.com/docs/en/channels), [reference](https://code.claude.com/docs/en/channels-reference)) | An MCP server that declares `claude/channel` can emit `notifications/claude/channel` events into a **running** session. It can also relay permission prompts. | Research preview. Stdio subprocess only, so the session must run on a machine the server can reach. Custom channels need `--dangerously-load-development-channels` (or an org allowlist). Team and Enterprise orgs must enable it. Events only arrive while the session is open. |
| **Scheduled tasks with an API trigger** ([docs](https://code.claude.com/docs/en/routines), [API](https://platform.claude.com/docs/en/api/claude-code/routines-fire)) | `POST /v1/claude_code/routines/{id}/fire` with a per-task bearer token and an optional `text` starts a **new** cloud session and returns its URL | Research preview, beta header `experimental-cc-routine-2026-04-01`. Hourly run caps. Every fire is a new session. There is no API to continue an existing one. `text` arrives wrapped as untrusted data, and the task's prompt must opt in to acting on it. |
| **Scheduled tasks with a GitHub event trigger** | A matching event on a repo with the Claude GitHub App starts a new session | Needs the App on the repo, so forks only, never Apache. One session per event, with hourly caps. |
| **Cross-session messaging** ([docs](https://code.claude.com/docs/en/cross-session-messaging)) | One Claude Code session can `SendMessage` to another, including cloud sessions, from a session connected to Remote Control | Session-to-session only, with no public HTTP entry point for a third-party service. Using it would mean running a "dispatcher" Claude session just to route events. |
| **PR activity subscription in a cloud session** | A session subscribed to a fork PR wakes on its comments and CI | This is what forces dummy "do not merge" PRs today. It only works while the session exists. |

**Conclusion:** no supported way exists for an external service to post into an *existing* idle cloud session. There are two supported ways to start work: start a *new* cloud session (API trigger), or push into a *running local* session (channel).

### 11.2 Design: wake *a* session, not *the* session

Because the dossier holds intent, the decision log, open feedback and pending actions, a fresh session is as good as the original one. upstreamr's `wake` dispatcher takes an event that needs an agent (new review, failed upstream CI, conflict in an L3 build, rejected action) and routes it through an adapter.

1. **`routine` (default).** One "upstreamr handler" scheduled task per workspace, with the fork repos attached and only an API trigger. Its saved prompt says, in effect: *"You handle upstreamr work items. The fire payload contains only a work-item id. Call `get_work_item` and `get_change` on the upstreamr MCP server and do what the work item asks. Never post upstream yourself. Use `request_action`."*
   - The `text` upstreamr sends carries **only an opaque work-item id**, never review content. The session fetches the content over authenticated MCP, so the untrusted-payload wrapper doesn't matter and nothing sensitive sits in the trigger.
   - **Debounce and coalesce** per change (for example a 10-minute quiet window, or immediately for `NeedsYou`), so a review with 12 inline comments is one run and the hourly caps hold.
   - The returned session URL is stored in `sessions` and shown on the change, so the developer can open it from the dashboard.
2. **`channel` (live local sessions).** `upstreamr channel` is a small stdio MCP server, shipped in the same binary, that declares `claude/channel`. It subscribes to the service over SSE for the changes this session has claimed, and forwards events as `<channel source="upstreamr" change="…">`. This suits long-running Claude Code workers on a workstation or in the self-hosted cluster. Custom channels currently need the development flag or an org allowlist entry. The Go MCP SDK should support the experimental capability, but this needs a spike.
3. **`fork-comment` (compatibility).** Post a summary comment on the change's *existing* fork PR, so a session already subscribed to it wakes up. It never creates PRs just to get a notification.
4. **`none`.** The work item stays in the dashboard. The developer taps **Dispatch**, which runs adapter 1 on demand.

**Leases** prevent two sessions from working the same change. `claim_change` takes a renewable lease (for example 30 minutes). The dispatcher delivers to the lease holder through `channel` if it is connected, and otherwise fires a routine only when no live lease exists.

**Watch item:** if Claude Code ships an API to post into an existing session, it becomes a fifth adapter. Nothing else in the design changes.

---

## 12. MCP surface for agents

Served on `/mcp` over Streamable HTTP by the same binary.

### 12.1 Auth and token scopes

- **Remote connectors** (claude.ai and Claude Code cloud): OAuth 2.1 following the MCP authorization spec, with upstreamr as the authorization server for its own workspace.
- **CLI and other agents:** static bearer tokens created in the dashboard, shown once and stored hashed.
- Scopes:
  - `changes:read`
  - `changes:write` (notes, links, splits, claims)
  - `actions:request` (queue amber/red actions)
  - `actions:green` (actions upstreamr may execute without approval, for agents that lack their own fork access)
  - optional `change_filter` (restrict a token to changes in given repos or categories)
- **No scope ever grants executing a red action.** It is unreachable over MCP by construction.

### 12.2 Tools

| Tool | Purpose |
|------|---------|
| `whoami` | Agent, workspace, scopes. |
| `list_changes(filter)` | By condition, category, repo, "needs agent", "claimed by me". |
| `get_change(id)` | The dossier: intent, decision log, landings (with states and URLs), revisions, conditions, open feedback, pending actions, recent timeline. |
| `get_work_item(id)` | What a wake asked for, with the relevant feedback items inlined. |
| `register_change(title, intent, landings[])` | Create a change, or attach a fork PR to an existing one. |
| `link_landing` / `unlink_landing` | Confirm or correct a proposed link. |
| `declare_split(change, upstream_landings[])` / `declare_merge(changes[], into)` | Explicit topology, no hand-written overrides. |
| `claim_change` / `release_change` | Leases. |
| `add_note(change, kind, body)` | Decision log entries (`intent`, `decision`, `note`). |
| `list_feedback(change)` / `resolve_feedback(item, state, revision?)` | Work through review comments. Marking an item `addressed` links it to the fixing revision. |
| `request_action(change, kind, payload)` | Queue `upstream.open_pr`, `upstream.comment`, `upstream.reply_review`, `upstream.update_pr`, `upstream.close_pr`, `integration.include`, `integration.exclude`, `change.drop`. Returns the action id, tier, content hash and lint results (disclosure profile). |
| `get_action(id)` | Status: pending, approved, rejected with a note, executed with the result URL, failed. |
| `next_events(since, wait≤50s)` | Long-poll for clients that can't use channels. Bounded, so it doesn't hold a session open. |

**Resources:** `upstreamr://change/{id}` (the dossier as Markdown) and `upstreamr://change/{id}/diff` (the current revision's combined diff).

### 12.3 Guardrails

- Review text from upstream is untrusted content. MCP responses wrap it, and the tool descriptions say so. An upstream comment can't create an action. Only an agent can, and red actions still need the developer.
- Payload size caps, and per-agent rate limits on `request_action`.

---

## 13. Dashboard

A Vue 3 PWA (Vite, Pinia, Vue Router) embedded in the binary. It updates live over SSE, and Web Push (VAPID) notifies the phone when something waits for the developer. It is designed for the phone first and still useful on a desktop.

**Waiting for you** (home)
- Approval batches for red actions, and anything amber not auto-approved. Approve all, approve some, or reject with a note.
- Human-only feedback: a maintainer asking a design question, or a review the agent marked "needs human".
- Problems: `Drifted`, `Conflicted`, upstream CI failing with "probably caused by this change".

**In flight**
- A board with a lane per lifecycle stage (review → integrated → deployed → upstream open → merged/dropped). A card shows the category, the repos touched, condition chips and the age in its stage.
- Filters: repo, category, agent, "stale > N days".

**Done**
- What got integrated, deployed, upstreamed or dropped, by week.

**Change detail**
- A timeline that merges fork, upstream, CI, agent notes and approvals.
- Landings across repos, with a range-diff between revisions, the dossier, and the sessions that worked on it (with links).

**Insights** (grows with L4)
- Cycle times (fork opened → integrated → deployed → upstream merged).
- Carry-stack size over time.
- Upstream review latency per repo and maintainer.
- Flaky-test list, and actions approved, rejected or edited.

---

## 14. Capability roadmap

| Level | Name | Delivers | Replaces |
|-------|------|----------|----------|
| **L1** | Observe | Repos and App setup, webhook and notification intake, change ledger with automatic linking (section 7), conditions and drift detection, read-only dashboard, deployment hook | The tracker issue and its overrides |
| **L2** | Relay | MCP server and tokens, dossiers and notes, feedback items, `request_action`, red and amber approval batches with content hashes, disclosure linting, `executor`, wake adapters (routine, fork-comment, none), Web Push | The upstream bridge, copy-paste, dummy PRs |
| **L3** | Reconcile | Desired set per integration target, derived `integration` (merge or replay), automatic drop of merged changes, conflict detection and agent wake, candidate CI gate, one-tap rollback, `channel` adapter | Hand-merging into `integration`, and drift as a category |
| **L4** | Insight | Flake history across upstream CI runs, with "caused vs flaky" scoring from test-to-file overlap with the change's diff. Maintainer review patterns (what they ask for, typical latency). Prod health tied to changes via deployment builds. | Recognising flaky failures by hand |
| **L5** | Autopilot | Standing policies for amber, such as automatic exclusion of a change when prod regresses after the build that introduced it. *Templated* red actions, such as "rebase-only update of an upstream PR branch", pre-approved as a template with the content hash checked against the template. Agent-drafted review replies presented as one-tap approvals. | Most per-action taps |

L5 never sends public text without the developer's explicit tap by default. Any "send unless vetoed" mode for red actions is opt-in per upstream, and it conflicts with the ASF's "review it or label it" rule unless the text is labelled.

Suggested first milestone: L1 plus the MCP read tools from L2. That gives agents and the developer a shared view immediately and exercises identity matching on the real 40-change history before anything writes upstream.

---

## 15. Security and privacy

- **Secrets:** the upstream token and forge App keys are encrypted at rest (AES-GCM, with a key from the environment, a KMS or a Kubernetes Secret). They are decrypted only in `executor` and the poller, and never logged.
- **Nothing public:** no trailers, labels, comments or branches are created for tracking. The only public writes are approved red actions. On forks, upstreamr writes only `integration-next`, `integration` and build tags.
- **Audit:** the event log is append-only and records every approval (who, when, which hashes, which device) and every execution result.
- **Multi-tenant later:** workspace isolation is enforced in the store layer, not in handlers.

---

## 16. Prior art and what we take from it

| Prior art | Takeaway |
|-----------|----------|
| **OpenShift carry patches** for its Kubernetes fork (`UPSTREAM: <carry>:`, `UPSTREAM: <drop>:`, `UPSTREAM: 12345:` commit prefixes, and a rebase process that replays carries onto each new upstream) | The fork → carry → upstream lifecycle and the "drop when upstream has it" rule are exactly L3. We keep their *state* service-side instead of in commit subjects. |
| **Gerrit** `Change-Id` | The change, not the commit, is the unit, and revisions are "patch sets". We keep the model but infer identity with patch-ids instead of a trailer. |
| **`git patch-id --stable`, `git range-diff`, `git merge-tree --write-tree`, `git replay`** | The whole identity and reconcile engine, run on bare repos with no worktree. |
| **ghstack, Graphite, Sapling** | Stacked changes need stable identity across rewrites and per-change PRs. Their metadata lives in commits or a hosted service. We take the dashboard ergonomics, not the storage. |
| **Debian `gbp pq`** | The patch queue as the source of truth for a derived branch. This is what `build: replay` is. |
| **Kubernetes controllers** | Level-triggered reconcile, status conditions, resync. This is the shape of the workers. |

---

## 17. Open questions

1. **Deploy signal.** Which source of "deployed SHA" fits the current cluster: an Argo CD notification, the Helm release annotation, or a pipeline hook?
2. **`Generated-by:` trailer on upstream commits.** The ASF recommends it, and it identifies a tool, not a change. Do we turn it on for the `asf` profile, or only disclose in PR bodies?
3. **L3 build mode.** Should the default be `merge` (stable SHAs) or `replay` (linear carry stack)? The recommendation is `merge` until the carry stack gets long.
4. **Channels.** Does a Go stdio server with the experimental `claude/channel` capability register cleanly, and is it worth asking for an org allowlist entry instead of the development flag? This needs a spike before L3.
5. **Routine caps and cost.** At about 40 changes and several reviews a day, does debouncing keep us comfortably inside the hourly caps? This should be measured during L2.
6. **Multiple humans.** The design allows several members per workspace. Does red-tier approval stay with the PR author only, or can a teammate approve?

---

## Sources

- Problem brief: *Keeping track of AI-generated changes across forks and upstream* (2026-12-13)
- Claude Code channels: https://code.claude.com/docs/en/channels and https://code.claude.com/docs/en/channels-reference
- Claude Code scheduled tasks (routines) and API trigger: https://code.claude.com/docs/en/routines and https://platform.claude.com/docs/en/api/claude-code/routines-fire
- Claude Code cross-session messaging: https://code.claude.com/docs/en/cross-session-messaging
- ASF Generative Tooling Guidance: https://apache.org/legal/generative-tooling.html
- GitHub personal access token limitations: https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens
