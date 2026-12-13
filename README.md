# upstreamr

upstreamr tracks changes and issues across forks, an integration branch and upstream projects. It shows the developer what is waiting for them, what is in flight and what is done, relays upstream reviews and CI to agents over MCP, and queues outward actions for batch approval.

It is one Go binary with an embedded Vue dashboard and a SQLite database. See [docs/design.md](docs/design.md) for the design.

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

Other commands: `upstreamr migrate`, `upstreamr backup -o FILE`, `upstreamr version`.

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
| `web/` | Vue 3 dashboard (Vite, Pinia, Vue Router), embedded with `go:embed` |
