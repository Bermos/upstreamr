# Setting up upstreamr

This guide covers what you set up by hand: the GitHub OAuth App, secrets, deployment, and connecting your agents. Everything else is configured in the dashboard.

## 1. Register a GitHub OAuth App

upstreamr signs you in with GitHub and uses your OAuth token to read upstream repos and, after you approve each action, write to them. It never writes upstream without your approval.

1. Go to **GitHub → Settings → Developer settings → OAuth Apps → New OAuth App**.
2. **Homepage URL**: your upstreamr URL, for example `https://upstreamr.example.com`.
3. **Authorization callback URL**: `https://upstreamr.example.com/auth/github/callback`.
4. Create it, then generate a client secret.

upstreamr requests the scopes `read:user public_repo`. If any of your forks are private, set `github.scopes: "read:user repo"` instead.

> A fine-grained personal access token won't work for this: it can't write to public repos you're not a member of (for example `apache/*`).

## 2. Secrets

Set these as environment variables (a Kubernetes Secret, a `.env` file kept outside git, or similar):

| Variable | What it is | How to make it |
|----------|------------|----------------|
| `UPSTREAMR_SECRET_KEY` | Encrypts stored tokens (GitHub, routine tokens). Keep it stable: if you lose it, stored tokens can't be decrypted and you sign in again. | `openssl rand -base64 32` |
| `UPSTREAMR_GITHUB_CLIENT_ID` | The OAuth App client id (or set `github.client_id` in the config) | from step 1 |
| `UPSTREAMR_GITHUB_CLIENT_SECRET` | The OAuth App client secret | from step 1 |
| `UPSTREAMR_GITHUB_WEBHOOK_SECRET` | Verifies fork webhooks (optional, see step 5) | `openssl rand -hex 32` |
| `UPSTREAMR_DEPLOY_TOKEN` | Lets your deploy pipeline report deployments (optional, see step 7) | `openssl rand -hex 32` |
| `UPSTREAMR_PUBLIC_URL` | The external HTTPS URL. OAuth callbacks and the MCP endpoint use it. | |
| `UPSTREAMR_ALLOWED_LOGINS` | Comma-separated GitHub logins allowed to sign in. The first one to sign in becomes owner. | |

If `UPSTREAMR_SECRET_KEY` is missing, upstreamr generates one in the data directory and logs a warning. That's fine for trying it out, but set it explicitly in production.

## 3. Configuration file

Copy [`upstreamr.example.yaml`](../upstreamr.example.yaml) to `upstreamr.yaml` and edit the repos and integration targets. Repos, targets, categories, the schedule and policies can all be changed in the dashboard later. The file only seeds them.

## 4. Deploy

upstreamr is one binary that keeps its database and git mirrors in the data directory (`/data` in the container). It must be reachable over **HTTPS** at `UPSTREAMR_PUBLIC_URL` for claude.ai connectors to work.

### Docker

```sh
docker build -t upstreamr .
docker run -d --name upstreamr -p 8080:8080 \
  -v upstreamr-data:/data \
  -v $PWD/upstreamr.yaml:/etc/upstreamr.yaml:ro \
  -e UPSTREAMR_CONFIG=/etc/upstreamr.yaml \
  --env-file upstreamr.env \
  upstreamr
```

Put a TLS-terminating proxy (Caddy, nginx, an ingress) in front of it. Long-polling (`next_work_items`) and SSE need a proxy read timeout of at least 60 seconds and response buffering turned off for `/api/stream`, `/api/agent/stream` and `/mcp`.

### Kubernetes

Run one replica (SQLite) with a PersistentVolumeClaim mounted at `/data`, the secrets from step 2 as environment variables, and the config file from a ConfigMap. Liveness and readiness probe: `GET /healthz`.

### Backups

`upstreamr backup -o /data/backup.db` writes a consistent copy of the database while the server runs. The git mirrors in `/data/git` can always be rebuilt and don't need a backup.

## 5. Fork webhooks (optional)

Without webhooks upstreamr polls (GitHub notifications as a doorbell, plus a sweep of every watched repo). Webhooks on your **forks** make fork events immediate.

On each fork: **Settings → Webhooks → Add webhook**

- Payload URL: `https://upstreamr.example.com/hooks/github`
- Content type: `application/json`
- Secret: `UPSTREAMR_GITHUB_WEBHOOK_SECRET`
- Events: pull requests, pull request reviews, pull request review comments, issues, issue comments, check suites, statuses and pushes.

Upstream repos you don't own are always polled through your OAuth token.

## 6. Connect your agents

Every agent is listed in **Settings → Agents & inbox**. An agent's inbox gets work when something needs it: a new review, an issue comment, failing upstream CI, a conflict in an integration build or a rejected action.

### Claude Projects (claude.ai)

1. In the project, add a custom connector with the URL `https://upstreamr.example.com/mcp`.
2. claude.ai opens upstreamr's consent page. Choose "New agent" (client: Claude Project) or an existing agent, pick the permissions, and allow.
3. Ask the project to call `get_check_schedule` and create one scheduled task per cron entry it returns, each with this prompt:

   > Call `next_work_items` on upstreamr. For each item, call `get_item`, do what it asks, queue anything outward with `request_action`, and call `complete_work_item`.

   With the default schedule that's every 15 minutes in working hours and hourly otherwise. When you change the schedule or add a pause, the project gets a `schedule_changed` work item and updates its tasks on the next check.

### Claude Code in the cloud (routines)

1. Create a routine with your fork repos attached and an **API trigger**. Copy its trigger id (`trig_…`) and token (`sk-ant-oat01-…`).
2. Give the routine access to upstreamr: add the connector `https://upstreamr.example.com/mcp`, or a static token from the dashboard. Its environment's network policy must allow your upstreamr host.
3. In **Settings → Agents & inbox**, add an agent with client "Claude Code (cloud)" and delivery "Routine fire", and paste the trigger id and token.

upstreamr fires the routine with only work item ids in the text, never review content, so nothing sensitive goes through the trigger. Fires are coalesced to at most one every 5 minutes per agent. The session URL is stored on the work item.

### Claude Code on your machine (channel)

1. Create an agent with client "Claude Code (local)" and delivery "Channel", and create a token for it.
2. Add upstreamr's MCP server and the channel to your project's `.mcp.json`:

   ```json
   {
     "mcpServers": {
       "upstreamr": {
         "type": "http",
         "url": "https://upstreamr.example.com/mcp",
         "headers": { "Authorization": "Bearer ${UPSTREAMR_TOKEN}" }
       },
       "upstreamr-channel": {
         "command": "upstreamr",
         "args": ["channel"],
         "env": { "UPSTREAMR_URL": "https://upstreamr.example.com", "UPSTREAMR_TOKEN": "${UPSTREAMR_TOKEN}" }
       }
     }
   }
   ```

3. Start Claude Code with the channel enabled. Custom channels are a research preview and need the development flag:

   ```sh
   claude --dangerously-load-development-channels server:upstreamr-channel
   ```

Work items then arrive in the running session as channel events.

### Any other MCP agent

Create a static token in the dashboard and point the agent at `/mcp` with `Authorization: Bearer <token>`. `next_work_items` long-polls for up to 50 seconds, so a simple loop works.

## 7. Deployments

`Deployed` needs to know which SHA production runs. Have your deploy pipeline (or an Argo CD notification) report it:

```sh
curl -fsS -X POST https://upstreamr.example.com/api/deployments \
  -H "Authorization: Bearer $UPSTREAMR_DEPLOY_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"environment": "prod", "sha": "'"$GIT_SHA"'", "source": "argocd"}'
```

`environment` must match the integration target's environment. When the SHA belongs to an integration build, upstreamr resolves it to the exact set of changes in that build.

## 8. Moving integration to L3 (derived branch)

1. In **Settings → Integration**, turn on "Rebuild from desired set" for the target.
2. Fill the desired set with the changes that are in `integration` today, in the order you want them applied.
3. upstreamr builds a candidate and pushes it to `<branch>-next` (for example `integration-next`). Open the build and click **Compare** to see how it differs from the current hand-merged branch. Fix the order or the set until the trees match.
4. Once fork CI is green on the candidate, upstreamr asks to promote it (amber; auto-approved when "auto-approve amber" is on). You can also click **Promote**. The previous tip is tagged `<branch>/<build-number>`, and **Roll back to this** on an older build moves the branch back.

Changes merged upstream drop out of the build automatically. A change that no longer applies is marked `Conflicted`, skipped, and its agent is woken to rebase it.

## 9. Local development

```sh
make build
UPSTREAMR_DEV=1 ./bin/upstreamr serve
```

With `UPSTREAMR_DEV=1` and no OAuth App configured, the login page offers a local dev sign-in on `localhost`.
