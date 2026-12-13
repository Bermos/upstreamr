# upstreamr: design

Status: draft for review · 2026-12-13

upstreamr tracks changes and issues that AI agents work on across forks, an integration branch that production deploys from, and the upstream projects those changes are meant for. It shows the developer what is waiting for them, and it relays work between agents and upstream so the developer stops being the message bus.

This document covers architecture, data model, identity, event intake, approvals, agent integration and a capability roadmap. It is a design, not an implementation plan. Section 17 lists the questions that still need an answer.

---

## 1. Decisions at a glance

| # | Question | Recommendation |
|---|----------|----------------|
| 1 | Where does it run? | One Go binary with the Vue dashboard embedded. SQLite for now, behind a **swappable store layer** so Postgres (or another database) can replace it later. **Self-hosted first** (container or Helm chart, behind SSO, reachable from a phone). The same binary runs on `localhost` for development. Every row carries a workspace id, so SaaS is a later deployment choice, not a rewrite. |
| 2 | Scope | **Many-to-many.** A *workspace* holds any number of repos (forks and upstreams on any forge), agent sessions, changes and issues. A change can span several repos and be worked on by several sessions over its life. |
| 3 | Claude integration | A **remote MCP server** (Streamable HTTP) on the same binary. Each agent gets its own scoped token. Agents read dossiers and *request* actions. They never hold the upstream credential. |
| 4 | Waking agents | upstreamr keeps a **work inbox per agent** and doesn't need to reach any particular session, because each item's dossier holds the context. How the agent finds out depends on the client. **Claude Projects** poll the inbox themselves with their own scheduled tasks, so no push is needed. **Claude Code** gets a fresh cloud session started through a scheduled task's API trigger, or a **channel** event if a local session is running. See section 11. |
| 5 | Identity | Private and service-side only. Nothing goes into commits or public text. A change is linked to PRs/MRs, the full history of head SHAs, and `git patch-id` values (per commit, per file and for the combined diff). Repos are keyed by forge id, so renames don't break links. |
| 6 | Event intake | Forks: a **GitHub App** (or GitLab project hooks) delivers webhooks. Upstream: the developer's **GitHub OAuth** token polls the **notifications API** with `If-Modified-Since` (a 304 doesn't count against the rate limit), then fetches only the PRs that changed, with ETags. Notification email is an optional doorbell. No GitHub Actions. |
| 7 | Approvals | Three **tiers** by audience and reversibility. Outward (red) actions are always approved by the developer, in **batches**, and each approval is bound to a **hash of the exact content**. AI disclosure is the agent's and developer's content, not something upstreamr adds. |
| 8 | Roadmap | L1 Observe → L2 Relay → **L3 Reconcile** (integration is *rebuilt* from a declared set of changes, so drift can't happen) → L4 Insight → L5 Autopilot. |

---

## 2. Problem and goals

The problem brief (Dec 13, 2026) describes one developer with many parallel AI threads. They produced about 40 changes in four days across three forks of Apache DevLake (code, website, Helm chart). The developer lost the overview, `integration` drifted silently, every review had to be copied by hand between Apache and the AI thread, and a review that arrived days later had no thread to go to. The fork-only GitHub Actions that exist today (a tracker issue and an upstream bridge) helped. They are still fork-bound, they poll every 15 minutes, they need hand-written identity overrides, and they rely on dummy "do not merge" PRs to wake agents.

**Goals**

- One view of every change and every upstream issue: where it is in review, whether it is in `integration`, whether it is deployed, and where it stands upstream.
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
- **Being an AI harness.** upstreamr doesn't run models, manage prompts, orchestrate agents or compete with the agent platforms, which have far more resources and will do that better. It handles the upstreaming (tracking, relaying, approvals, the integration branch) next to whichever agent the developer chooses. Everything agent-facing is plain MCP, so any agent works.
- Adding AI disclosure. upstreamr is not an AI and posts nothing of its own. Any AI-assistance disclosure that an upstream project asks for is part of the content the agent drafts and the developer approves.

---

## 3. Core concepts

The unit is a tracked **item**, not a PR. There are two kinds: a **Change** (code) and an **Issue** (a bug report, feature request or question). A PR, MR or issue is one *landing* of an item in one repo.

| Concept | Meaning |
|---------|---------|
| **Workspace** | The tenant boundary. Holds repos, integration targets, changes, agents, policies and members. A developer normally has one. |
| **Repo** | A repository on a forge (GitHub, GitLab), keyed by the forge's immutable id. It has a role (`upstream` or `fork`), and a fork links to its upstream. |
| **Integration target** | A branch on a fork that production deploys from (`integration`), its base (`upstream/main`), and the environment it deploys to. |
| **Change** | A logical unit of intent ("fix GitLab pagination when …"). It owns a dossier and has one or more landings, possibly across several repos. |
| **Issue** | A report the developer (or their agent) wants raised or followed upstream: a bug found in production, a feature request, a question to maintainers. It has a dossier and landings like a change, but no revisions or integration state. It can link to the changes that fix it. |
| **Landing** | A PR/MR or issue that carries all or part of an item: a fork PR, an upstream PR, several upstream PRs after a split, or a fork issue and its upstream counterpart. |
| **Revision** | A snapshot of the change's content: an ordered list of commits plus patch-ids. A rebase makes a new revision whose content is the same. An edit makes one whose content differs. |
| **Feedback item** | Something that needs a response: an upstream review comment, an issue comment, a requested change, a failed check, a question. It has a state (`open`, `addressed`, `wontfix`) and is linked to the revision that addressed it. |
| **Action** | Anything upstreamr does to the outside world on someone's behalf: open an upstream PR or issue, post a comment, rebuild `integration`. It has a tier, an exact payload, a content hash and an approval state. |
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

### Issues

Issues use the same dossier, feedback, action, approval and wake machinery as changes. They skip everything to do with code (revisions, patch-ids, integration). Their conditions are:

| Condition | True when |
|-----------|-----------|
| `UpstreamOpen` / `UpstreamClosed` | The state of the upstream issue. Closed records the reason (`completed`, `not_planned`, duplicate). |
| `AwaitingReply` | A maintainer asked something and nobody has answered yet. |
| `Linked` | One or more changes are linked as fixing it. When a linked change is `UpstreamMerged`, the issue is shown as "fixed upstream, close?" |
| `NeedsYou` | A pending red action or a human-only question. |

Typical flows: a production bug becomes a fork issue, then an upstream issue (red action), then a change that references it. A maintainer's question on an upstream issue becomes a feedback item and wakes the agent, like a review comment does.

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
- **SaaS-ready, not SaaS:** every table carries `workspace_id` and secrets are encrypted per workspace.
- **Swappable store.** SQLite is the only backend for now, but nothing outside `store` knows that. See section 6.1.

**Webhook reachability.** A self-hosted instance behind a firewall can still receive webhooks through any tunnel (Cloudflare Tunnel, Tailscale Funnel, an ingress). Without one, it falls back to polling the forks with ETags. This works, but is slower.

### Scope: many-to-many

```
Workspace ─┬─ Repos (upstream ⇄ fork links, any forge)
           ├─ Integration targets (fork branch → environment)
           ├─ Items (Changes, Issues) ── Landings (PRs, MRs, issues, in any repo)
           ├─ Agents ── work inbox ── Sessions ── leases on Items
           └─ Members, policies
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
  - { id: gh:apache/devlake,            role: upstream }
  - { id: gh:Bermos/devlake,            role: fork, upstream: gh:apache/devlake }
  - { id: gh:apache/devlake-helm-chart, role: upstream }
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
                 │ wake: agent inboxes ─▶ pull (MCP) | routine fire | channel | fork comment  │
                 │                                                                              │
                 │ api: REST+SSE for dashboard │ mcp: Streamable HTTP for agents │ web push    │
                 └──────────────────────────────────────────────────────────────────────────────┘
                         ▲ Vue PWA (embedded)          ▲ Claude Code / other MCP clients
```

**Go packages (sketch):** `forge` (GitHub and GitLab behind one interface), `intake`, `eventlog`, `ledger`, `identity` (patch-id and linking), `gitcache`, `reconcile`, `actions`, `approval`, `executor`, `wake`, `mcp`, `api`, `web` (embed), `store` (interfaces) with `store/sqlite` as the only implementation for now, `secrets`.

**Principles**

- **Event-sourced core.** Every intake produces an immutable event. The ledger is a projection, so it can be rebuilt after a bug fix in the linker. The append-only log is also the audit trail for approvals.
- **Level-triggered workers.** Like a Kubernetes controller, workers reconcile *observed* state against *desired* state on every event and on a slow resync. A missed webhook delays a reaction but never loses it.
- **Use the git CLI for git work.** `patch-id --stable`, `range-diff`, `merge-tree --write-tree` and `replay` are the reference implementations, and they work on bare repos without a worktree. `go-git` lacks parity for these. `gitcache` keeps one bare mirror per repo network, with fork and upstream as remotes of the same object store.
- **One credential boundary.** Only `executor` can read the upstream token. API, MCP and workers never see it.

---

## 6. Data model

One logical schema, `workspace_id` on every row. This list is abridged.

| Table | Key columns |
|-------|-------------|
| `workspaces` | id, name, settings |
| `members` | workspace_id, user_id, role |
| `repos` | id, forge, forge_repo_id (immutable), current_full_name, role, upstream_repo_id |
| `repo_names` | repo_id, full_name, valid_from, valid_to (rename history) |
| `integration_targets` | repo_id, branch, base_ref, environment, build_mode, desired_set_version |
| `items` | id (ULID), kind (`change`/`issue`), title, category, intent, created_by, conditions (json), current_revision_id (changes only) |
| `item_links` | from_item, to_item, kind (`fixes`/`superseded_by`/`related`) |
| `landings` | id, item_id, repo_id, number, kind (`pr`/`mr`/`issue`), side (`fork`/`upstream`), role (`whole`/`part`), state, head_repo, head_ref, base_ref (PRs only) |
| `landing_heads` | landing_id, sha, observed_at, cause (`opened`/`push`/`force_push`/`poll`) |
| `revisions` | id, change_id, seq, base_sha, commit_shas (json), combined_patch_id, rebase_of (nullable) |
| `commit_index` | repo_network, sha, patch_id, file_patch_ids (json), subject, authored_at |
| `feedback_items` | id, landing_id, source_kind, source_id, author, body_excerpt, url, state, addressed_in_revision |
| `actions` | id, item_id, kind, tier, payload (canonical json), content_hash, status, requested_by, approval_id, result |
| `approvals` | id, user_id, device, decided_at, decision, item_hashes (json), expires_at |
| `agents` / `tokens` | agent_id, name, client_kind, token_hash, scopes, item_filter |
| `work_items` | id, agent_id, item_id, reason, payload_ref, status (`queued`/`claimed`/`done`), created_at, delivered_via |
| `sessions` | id, agent_id, kind, external_url, last_seen |
| `leases` | item_id, session_id, expires_at |
| `notes` | item_id, author (human/agent), kind (`intent`/`decision`/`note`), body |
| `deployments` | target_id, environment, sha, observed_at |
| `events` | seq, workspace_id, source, type, payload, received_at |

### 6.1 Store layer

SQLite is the backend for now. It is a single file, needs no extra service, and is enough for one developer or a small team. It is designed to be replaced:

- `store` exposes Go interfaces per aggregate (`Items`, `Landings`, `Actions`, `EventLog`, …) and a `Tx` abstraction. Domain packages depend only on these interfaces.
- No SQLite-specific behaviour leaks out of `store/sqlite`. JSON columns, upserts and full-text search sit behind interface methods, not in callers' SQL.
- Migrations live per backend (`store/sqlite/migrations`, later `store/postgres/migrations`). One shared contract test suite runs against every backend.
- Because the event log is the source of truth (section 5), moving to another backend can also be done by replaying events into a fresh store.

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

- A **GitHub App** is installed on the forks only. It subscribes to `pull_request`, `pull_request_review`, `pull_request_review_comment`, `issues`, `issue_comment`, `push`, `check_suite`, `check_run`, `workflow_run` and `repository` (for renames).
- **GitLab:** project or group webhooks for merge request, issue, push, pipeline, note and job events.
- Webhooks are verified (HMAC), deduplicated by delivery id, and written to the event log before any processing.
- **Resync:** a slow sweep (for example every 30 minutes) with conditional requests catches anything missed while the instance was down.

### 8.2 Upstream (repos the developer does not own): GitHub OAuth

The Apache organisation will never install the App, so upstream is read and written with the **developer's own credential**, obtained through **GitHub OAuth**, stored encrypted and readable only by `executor` and the poller.

- **Decision: an OAuth App sign-in with the `public_repo` scope** (`repo` if a private upstream is ever needed). The developer clicks "Connect GitHub", sees the scope on GitHub's consent screen, and can revoke it there at any time. No pasted tokens.
- **Why not the alternatives.** Fine-grained PATs **cannot write** to public repositories where the user isn't a member. They are read-only there, so they can't open PRs or comment on `apache/*`. A GitHub App user token is limited to repos where the App is installed. A classic PAT would work, but it is pasted by hand, often has no expiry and is harder to scope or revoke.
- **Two GitHub registrations, one setup wizard.** The GitHub App (fork webhooks, section 8.1) and the OAuth App (the developer's identity and upstream writes) are separate registrations. A self-hosted install creates both from a setup page, using the App manifest flow for the GitHub App. On GitLab, one OAuth application covers both.
- **Doorbell: notifications API.** `GET /notifications` with `If-Modified-Since`. A `304 Not Modified` doesn't count against the primary rate limit, and the poll respects the `X-Poll-Interval` header (usually 60 s). Notifications arrive for PRs and issues the developer authored, was mentioned in or is subscribed to, which covers every upstream PR and issue they open.
- **Fetch: conditional requests.** For each thread that changed, upstreamr fetches the PR or issue, reviews, comments and check runs with `If-None-Match` ETags, so unchanged resources cost nothing. Watched upstream PRs that are open also get a low-frequency ETag sweep as a safety net.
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
| **Green** | Private to the fork, reversible | Push to a fork branch, open or update a fork PR or issue, comment on them, add notes | The agent, alone. These usually happen with the agent's own fork access and not through upstreamr. |
| **Amber** | Affects your production, reversible | Include or exclude a change in the desired set, promote `integration-next` → `integration` | Policy. Auto-approved when the fork PR is approved and CI is green, otherwise a card. Always revertible with one tap. |
| **Red** | Public, speaks for you, not reversible | Open an upstream PR or issue, comment, reply to a review, edit an upstream PR or issue body, close an upstream PR or issue | **Always the developer.** Batched and bound to content. |

### 10.2 Content-bound batch approval

- Each action has a **canonical payload**: target repo id, endpoint kind, PR or issue number, head SHA, title, body, inline-comment positions. Its `content_hash` is SHA-256 over the canonical JSON.
- The dashboard's *Waiting for you* view groups pending red actions into a **batch** ("7 outward actions on 4 items"). Each item shows a rendered preview and, for code, the exact head SHA.
- Approving a batch writes one `approvals` row listing every approved hash, with the user, device and expiry.
- `executor` **recomputes the hash just before sending** and refuses on mismatch. An agent that edits an action after approval invalidates it. A push to the head branch after approval invalidates an "open PR at SHA X" action.
- Items can be approved, rejected, or sent back with a note, which becomes a feedback item for the agent.
- Approvals expire (default 24 h), so a stale tap doesn't fire tomorrow.

### 10.3 AI disclosure is not upstreamr's job

upstreamr is not an AI and posts nothing in its own voice. It relays content that the agent drafts and the developer approves. Any AI-assistance disclosure that an upstream project asks for (for example the [ASF Generative Tooling Guidance](https://apache.org/legal/generative-tooling.html)) stays where it is today: in the agent's drafted text and commits, under the developer's review. upstreamr neither adds nor removes it, and it adds no marker of its own.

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

Claude Projects (claude.ai) are a different case from Claude Code sessions. A project can run its own **scheduled tasks** (the same scheduled-task system also creates tasks for claude.ai chat when no repository is attached, per the [docs](https://code.claude.com/docs/en/routines)) and can call remote MCP connectors from them. So a project can *wake itself* and pull from upstreamr, and nothing needs to be pushed into it.

### 11.2 Design: an inbox per agent, delivered per client

Because the dossier holds intent, the decision log, open feedback and pending actions, a fresh session is as good as the original one. So upstreamr never tries to reach *the* session that wrote the code.

**The core primitive is a work inbox per agent.** When an event needs an agent (new review, issue comment, failed upstream CI, conflict in an L3 build, rejected action), upstreamr adds a **work item** to the inbox of the agent that owns the item (or the workspace's default agent). Each work item points at an item and says what is needed. Events are **debounced and coalesced** per item (for example a 10-minute quiet window, or immediately for `NeedsYou`), so a review with 12 inline comments is one work item.

How the agent learns about its inbox depends on the client. Each agent token records its `client_kind`:

| Client | Delivery | How it works |
|--------|----------|--------------|
| **Claude Projects** (claude.ai) | **Pull** (default) | The project has upstreamr connected as a remote MCP connector, and recurring scheduled tasks that follow the workspace's check schedule (section 11.3) and whose prompt is: *"Call `next_work_items` on upstreamr. For each item, call `get_item`, do what it asks, and queue anything outward with `request_action`."* An empty inbox costs one cheap tool call. upstreamr pushes nothing, so this works with no Claude-side API at all. The project's coordinator can hand each item to a thread of its own, so a review that lands days later gets a home without a dummy PR. |
| **Claude Code, cloud** | **Push: `routine` fire** | One "upstreamr handler" scheduled task with the fork repos attached and only an API trigger. upstreamr calls `/fire` with **only an opaque work-item id** as `text`, never review content. The session fetches the content over authenticated MCP, so the untrusted-payload wrapper doesn't matter and nothing sensitive sits in the trigger. The returned session URL is stored and shown on the item. Coalescing keeps runs under the hourly caps. |
| **Claude Code, local or self-hosted worker** | **Push: `channel`** | `upstreamr channel` is a small stdio MCP server, shipped in the same binary, that declares `claude/channel`. It subscribes to the service over SSE for the agent's inbox and forwards each work item as `<channel source="upstreamr" item="…">` into the running session. Custom channels currently need the development flag or an org allowlist entry, and a Go server with this experimental capability needs a spike. |
| **Any other MCP agent** | **Pull** | `next_work_items(wait≤50s)` long-polls, so any agent with a loop or a scheduler can use it. |
| **Compatibility** | **`fork-comment`** | Post a summary comment on the item's *existing* fork PR or issue, so a session already subscribed to it wakes up. It never creates PRs or issues just to get a notification. |

Push adapters only speed things up. The inbox is always the source of truth, so a missed fire or a closed channel delays work but never loses it. The dashboard also has a **Dispatch** button that pushes one work item on demand.

**Leases** prevent two sessions from working the same item. `claim_item` takes a renewable lease (for example 30 minutes). A claimed work item isn't delivered again until the lease expires.

**Watch item:** if Claude Code or Claude Projects ship an API to post into an existing session or thread, it becomes one more delivery adapter. Nothing else in the design changes.

### 11.3 Check schedule, pauses and away notices

Pull clients check their inbox on a schedule that the developer sets once in upstreamr.

**Defaults**

| Period | Check interval |
|--------|----------------|
| Working hours (default Mon–Fri, 08:00–18:00, in the developer's time zone) | Every **15 minutes** |
| Outside working hours, weekends included | Every **hour** |
| Pause (vacation, leave, focus time) | No checks, or one daily digest if enabled |

Working hours, weekdays, both intervals and the time zone are configurable per workspace, and an agent can override them.

**How a Claude Project follows the schedule.** upstreamr can't change a project's scheduled tasks itself. It publishes the schedule instead. `get_check_schedule` returns cron expressions (for the defaults: `*/15 8-17 * * 1-5` for working hours, `0 0-7,18-23 * * 1-5` and `0 * * * 0,6` for the rest) plus the time zone and any pause windows. The project's setup creates matching scheduled tasks from it. When the schedule changes, upstreamr queues a `schedule_changed` work item, so the project re-syncs on its next check. upstreamr also enforces the schedule on its side. An off-hours check returns only work items marked urgent, and everything else waits for the next working-hours check. A check that comes too early costs one empty call, never duplicate work.

**Pauses.** A pause has a start, an end and an optional note. It is set from the dashboard, in one tap from the phone ("away until Monday"), or from a calendar later. During a pause:

- Work items still queue, but no push adapter fires and pull checks return nothing, unless the developer allowed a daily digest.
- Agents can keep working on green actions if the developer chooses "agents keep going". Red and amber items wait in *Waiting for you*.
- Approvals don't expire during the pause. Their 24-hour expiry restarts when the pause ends, so nothing goes stale while the developer is away.
- When the pause ends, the dashboard opens on a catch-up view of what arrived.

**Optional away notice.** A pause can also tell other people the developer is away. Every channel is opt-in:

| Audience | How | Tier |
|----------|-----|------|
| Agents | `whoami` and `get_item` report `developer_away_until`, so agents don't expect a quick approval and can plan around it. | Internal, automatic |
| Upstream reviewers | When a maintainer comments on an open upstream PR or issue during the pause, upstreamr drafts a short reply ("Thanks, I'm away until 5 Jan and will follow up then"). It is posted at most once per landing per pause. | **Red.** It speaks for the developer in public, so the text is approved once when the pause is set, and only that exact template (content hash) can be sent. |
| GitHub profile | Set the GitHub user status to busy, with the return date. | Needs the `user` OAuth scope and GitHub's GraphQL `changeUserStatus`, so it is the last to build. |

The away notice is off by default. Most upstream reviews can simply wait, and a public auto-reply should be a deliberate choice.

---

## 12. MCP surface for agents

Served on `/mcp` over Streamable HTTP by the same binary.

### 12.1 Auth and token scopes

- **Remote connectors** (Claude Projects and Claude Code cloud): OAuth 2.1 following the MCP authorization spec, with upstreamr as the authorization server for its own workspace.
- **CLI and other agents:** static bearer tokens created in the dashboard, shown once and stored hashed.
- Each token records its `client_kind` (`claude-project`, `claude-code-cloud`, `claude-code-local`, `other`), which picks the delivery adapter (section 11.2).
- Scopes:
  - `items:read`
  - `items:write` (notes, links, splits, claims)
  - `actions:request` (queue amber/red actions)
  - `actions:green` (actions upstreamr may execute without approval, for agents that lack their own fork access)
  - optional `item_filter` (restrict a token to items in given repos or categories)
- **No scope ever grants executing a red action.** It is unreachable over MCP by construction.

### 12.2 Tools

The tool set is deliberately small and agent-agnostic. It describes upstreaming work, not how an agent should think or run.

| Tool | Purpose |
|------|---------|
| `whoami` | Agent, workspace, scopes, client kind, and `developer_away_until` during a pause. |
| `get_check_schedule` | The check schedule as cron expressions plus time zone and pause windows (section 11.3). |
| `next_work_items(wait≤50s)` | The agent's inbox (section 11.2). Returns at once if anything is queued, otherwise long-polls briefly. |
| `list_items(filter)` | Changes and issues by kind, condition, category, repo, "needs agent", "claimed by me". |
| `get_item(id)` | The dossier: intent, decision log, landings (with states and URLs), linked items, conditions, open feedback, pending actions, recent timeline. For changes also revisions. |
| `register_item(kind, title, intent, landings[])` | Create a change or issue, or attach a fork PR or issue to an existing one. |
| `link_landing` / `unlink_landing` | Confirm or correct a proposed link. |
| `link_items(from, to, kind)` | For example an issue `fixes` link from a change. |
| `declare_split(change, upstream_landings[])` / `declare_merge(changes[], into)` | Explicit topology, no hand-written overrides. |
| `claim_item` / `release_item` | Leases. |
| `add_note(item, kind, body)` | Decision log entries (`intent`, `decision`, `note`). |
| `list_feedback(item)` / `resolve_feedback(feedback, state, revision?)` | Work through review and issue comments. Marking feedback `addressed` on a change links it to the fixing revision. |
| `request_action(item, kind, payload)` | Queue `upstream.open_pr`, `upstream.open_issue`, `upstream.comment`, `upstream.reply_review`, `upstream.update`, `upstream.close`, `integration.include`, `integration.exclude`, `item.drop`. Returns the action id, tier and content hash. |
| `get_action(id)` | Status: pending, approved, rejected with a note, executed with the result URL, failed. |

**Resources:** `upstreamr://item/{id}` (the dossier as Markdown) and `upstreamr://item/{id}/diff` (a change's current combined diff).

### 12.3 Guardrails

- Review text from upstream is untrusted content. MCP responses wrap it, and the tool descriptions say so. An upstream comment can't create an action. Only an agent can, and red actions still need the developer.
- Payload size caps, and per-agent rate limits on `request_action`.

---

## 13. Dashboard

A Vue 3 PWA (Vite, Pinia, Vue Router) embedded in the binary. It updates live over SSE, and Web Push (VAPID) notifies the phone when something waits for the developer. It is designed for the phone first and still useful on a desktop.

**Waiting for you** (home)
- Approval batches for red actions, and anything amber not auto-approved. Approve all, approve some, or reject with a note.
- Human-only feedback: a maintainer asking a design question on a PR or issue, or a review the agent marked "needs human".
- Problems: `Drifted`, `Conflicted`, upstream CI failing with "probably caused by this change".

**In flight**
- A board with a lane per lifecycle stage (review → integrated → deployed → upstream open → merged/dropped). A card shows the category, the repos touched, condition chips and the age in its stage.
- Issues get their own lanes (fork → upstream open → answered → closed), with linked changes shown on the card.
- Filters: kind, repo, category, agent, "stale > N days".

**Done**
- What got integrated, deployed, upstreamed or dropped, by week.

**Item detail** (change or issue)
- A timeline that merges fork, upstream, CI, agent notes and approvals.
- Landings across repos, linked items, a range-diff between revisions (changes), the dossier, and the sessions that worked on it (with links).

**Insights** (grows with L4)
- Cycle times (fork opened → integrated → deployed → upstream merged).
- Carry-stack size over time.
- Upstream review latency per repo and maintainer.
- Flaky-test list, and actions approved, rejected or edited.

---

## 14. Capability roadmap

| Level | Name | Delivers | Replaces |
|-------|------|----------|----------|
| **L1** | Observe | Repos, GitHub App and OAuth setup, webhook and notification intake, ledger of changes and issues with automatic linking (section 7), conditions and drift detection, read-only dashboard, deployment hook | The tracker issue and its overrides |
| **L2** | Relay | MCP server and tokens, dossiers and notes, feedback items, `request_action`, red and amber approval batches with content hashes, `executor`, agent inboxes with pull delivery (Claude Projects, any MCP agent) and `routine` and `fork-comment` push, Web Push | The upstream bridge, copy-paste, dummy PRs |
| **L3** | Reconcile | Desired set per integration target, derived `integration` (merge or replay), automatic drop of merged changes, conflict detection and agent wake, candidate CI gate, one-tap rollback, `channel` adapter | Hand-merging into `integration`, and drift as a category |
| **L4** | Insight | Flake history across upstream CI runs, with "caused vs flaky" scoring from test-to-file overlap with the change's diff. Maintainer review patterns (what they ask for, typical latency). Prod health tied to changes via deployment builds. | Recognising flaky failures by hand |
| **L5** | Autopilot | Standing policies for amber, such as automatic exclusion of a change when prod regresses after the build that introduced it. *Templated* red actions, such as "rebase-only update of an upstream PR branch", pre-approved as a template with the content hash checked against the template. Agent-drafted review replies presented as one-tap approvals. | Most per-action taps |

L5 never sends public text without the developer's explicit tap by default. Any "send unless vetoed" mode for red actions is opt-in per upstream. Note that upstream AI policies (for example the ASF's "review it or label it") then apply to text the developer hasn't reviewed.

Suggested first milestone: L1 plus the MCP read tools from L2. That gives agents and the developer a shared view immediately and exercises identity matching on the real 40-change history before anything writes upstream.

---

## 15. Security and privacy

- **Secrets:** the developer's GitHub OAuth token and the forge App keys are encrypted at rest (AES-GCM, with a key from the environment, a KMS or a Kubernetes Secret). They are decrypted only in `executor` and the poller, and never logged.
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
2. **L3 build mode.** Should the default be `merge` (stable SHAs) or `replay` (linear carry stack)? The recommendation is `merge` until the carry stack gets long.
3. **Channels.** Does a Go stdio server with the experimental `claude/channel` capability register cleanly, and is it worth asking for an org allowlist entry instead of the development flag? This needs a spike before L3.
4. **Routine caps and cost.** At about 40 changes and several reviews a day, does debouncing keep us comfortably inside the hourly caps? This should be measured during L2.
5. **Multiple humans.** The design allows several members per workspace. Does red-tier approval stay with the PR author only, or can a teammate approve?

---

## Sources

- Problem brief: *Keeping track of AI-generated changes across forks and upstream* (2026-12-13)
- Claude Code channels: https://code.claude.com/docs/en/channels and https://code.claude.com/docs/en/channels-reference
- Claude Code scheduled tasks (routines) and API trigger: https://code.claude.com/docs/en/routines and https://platform.claude.com/docs/en/api/claude-code/routines-fire
- Claude Code cross-session messaging: https://code.claude.com/docs/en/cross-session-messaging
- ASF Generative Tooling Guidance: https://apache.org/legal/generative-tooling.html
- Claude Projects and claude.ai scheduled tasks: see the scheduled tasks page above
- GitHub personal access token limitations: https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens
