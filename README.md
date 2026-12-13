# upstreamr

upstreamr tracks changes and issues across forks, an integration branch and upstream projects. It shows the developer what is waiting for them, what is in flight and what is done, relays upstream reviews and CI to agents over MCP, and queues outward actions for batch approval.

It is one Go binary with an embedded Vue dashboard and a SQLite database. See [docs/design.md](docs/design.md) for the design and [docs/setup.md](docs/setup.md) to set it up (GitHub OAuth App, secrets, deployment, connecting Claude Projects and Claude Code).

## Build

```sh
make build          # builds web/dist and bin/upstreamr
make test           # go vet, go test, eslint
```

You need Go (see `go.mod`), Node 22 and `git` at runtime.

## Run

```sh
./bin/upstreamr serve -config upstreamr.yaml
```

Start from [`upstreamr.example.yaml`](upstreamr.example.yaml). Other commands: `upstreamr migrate`, `upstreamr backup -o FILE`, `upstreamr channel` (stdio Claude Code channel for an agent's inbox), `upstreamr version`.

## Layout

| Path | What |
|------|------|
| `cmd/upstreamr` | CLI entry point |
| `internal/domain` | Core types (items, landings, actions, schedule, …) |
| `internal/store` | Store interfaces. Nothing outside `store/sqlite` knows the database. |
| `internal/store/sqlite` | SQLite backend and migrations |
| `internal/store/storetest` | Contract tests every backend must pass |
| `internal/config` | YAML config with env overrides for secrets |
| `internal/secrets` | AES-GCM encryption for tokens at rest |
| `internal/forge/github` | GitHub REST client (conditional requests, rate limits) |
| `internal/gitcache` | Bare git mirrors per repo network: patch-ids, range-diff, merge-tree |
| `internal/tracker` | Sync, identity matching, revisions, conditions, dossiers |
| `internal/actions` | Outward actions, content-bound approvals, executors |
| `internal/inbox` | Agent work inboxes, check schedule, pauses, away notices, push adapters |
| `internal/mcpserver` | MCP endpoint for agents |
| `internal/agentapi` | Dashboard endpoints for agents, approvals, pauses; MCP OAuth server |
| `internal/reconcile` | L3: derived integration branch, builds, promotion and rollback |
| `internal/opsapi` | Builds, desired set, deployments and insights endpoints |
| `internal/channel` | `upstreamr channel` stdio shim |
| `internal/api` | Core REST API, auth, SSE, SPA serving |
| `web/` | Vue 3 dashboard (Vite, Pinia, Vue Router), embedded with `go:embed` |
