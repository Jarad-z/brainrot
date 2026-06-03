# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project

Brainrot is a self-hosted collaborative AI workspace. Browsers and on-host daemons connect to a single Go server; daemons spawn `claude` CLI subprocesses per task card and stream JSON back over WebSocket. Module path: `github.com/zhangtema/brainrot` (Go 1.25.3).

## Common commands

Database (Postgres 17 in Docker, **port 5433** on host — port 5432 is occupied by a native Windows Postgres on this dev machine):

- Start DB: `./scripts/db-up.sh` (or `docker compose up -d postgres`)
- Stop DB: `./scripts/db-down.sh`
- Migrate: `./scripts/migrate.sh up` / `./scripts/migrate.sh down 1`
  - Default `DATABASE_URL`: `postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable`

Run:

- Server: `go run ./cmd/server`
- Daemon (after registration): `go run ./cmd/daemon --register <TOKEN> --server http://localhost:8080 --name dev` then `go run ./cmd/daemon`
- Password reset CLI: `go run ./cmd/resetpw`

Tests:

- Unit: `go test -short ./...`
- Single test: `go test -run TestName ./internal/daemon/...`
- Integration (Docker required): `go test -tags=integration ./...`
- E2E: `go test -tags=e2e ./test/e2e/...`
- Real Claude CLI: `go test -tags=claude_cli ./internal/daemon/backend/claude/...`
- Coverage: `./scripts/check-coverage.sh`

Windows-specific test notes:
- Do **not** pass `-race` locally — no gcc toolchain installed.
- `golang-migrate` file URLs must use opaque form on Windows: `file:D:/path/to/migrations` (not `file:///D:/...`).

Codegen:

- sqlc: regenerate DB layer after editing `pkg/db/queries/*.sql` or `migrations/*.sql`. Config: `sqlc.yaml`; output: `pkg/db/generated`.

## After pulling main (or any branch switch)

Run `./scripts/migrate.sh up` **before** restarting `cmd/server`. The server doesn't auto-migrate; new code that references a column added in an unrun migration fails with `column "X" does not exist (SQLSTATE 42703)` at the first DB call. That bubbles out as `400` from `/install-tokens`, `daemon --register`, etc., so the symptom looks like a registration bug rather than a schema-drift bug.

Quick check before debugging anything DB-shaped:
```bash
docker exec backend-postgres-1 psql -U brainrot -d brainrot -c "SELECT version, dirty FROM schema_migrations;"
ls migrations/ | tail -3
```
If `version` is lower than the highest `NNNNNN_*.up.sql` in `migrations/`, run `./scripts/migrate.sh up` first.

## Architecture

Read `docs/ARCHITECTURE.md` for the file-by-file map. The spec at `docs/superpowers/specs/2026-05-13-brainrot-ai-workspace-design.md` is authoritative.

Big-picture flow:

1. **`cmd/server`** — HTTPS REST + two WebSocket hubs. Wires services, handlers, hubs, the events bus, and the blob store.
2. **`cmd/daemon`** — long-lived process per user host. Registers via install token, holds a WS to the server, owns the local work directory tree, and spawns Claude CLI subprocesses per (card, agent).
3. **`internal/handler`** — thin HTTP/WS adapters. No business logic.
4. **`internal/service`** — business logic, RBAC, transactional flows.
5. **`internal/events`** — in-memory pubsub; the seam between writes (services) and fanout (hubs).
6. **`internal/realtime`** — browser WS hub; **`internal/daemonws`** — daemon WS hub. They subscribe to the events bus.
7. **`pkg/protocol`** — DTOs shared on the daemon↔server wire. When you change daemon/server messages, update here.
8. **`pkg/db`** — sqlc-generated (`pkg/db/generated`) plus hand-written queries in `pkg/db/queries`.
9. **`internal/daemon/backend/claude`** — wraps the real `claude` CLI; the `claude_cli` build tag gates tests that shell out to it.

Per-card workdir: daemons isolate work per (card, agent) under a managed directory tree; see `internal/daemon/workdir*.go` and `docs/per-card-workdir-proposal.md`. There is platform-specific code (`*_unix.go` / `*_windows.go`) — keep both implementations in sync.

WebSocket gotcha: never pass `r.Context()` into WS pump goroutines — it's canceled the moment the HTTP handler returns. Use a context derived from the hub/connection lifetime.

## Conventions

- **Before every commit (mandatory):**
  1. Run **code-reviewer** agent on the changes just written and address CRITICAL/HIGH findings.
  2. Run the test suite. `go test -short ./...` only compiles and exercises a handful of pure functions — it covers **zero** `internal/service` / `internal/handler` business logic (24 of 29 service test files and 17 of 18 handler test files are `//go:build integration`). A green `-short` bar is therefore **not** sufficient evidence that any endpoint or flow works. Concretely:
     - **Any** diff touching `internal/service/*` or `internal/handler/*` behavior: `go test -short ./...` **and** `go test -tags=integration ./...` are both **required** before commit (Docker Postgres on `:5433`; testcontainers spins up its own ephemeral DB). Do not treat the integration run as optional for these diffs.
     - Pure-function / non-service-handler diffs (e.g. `pkg/protocol`, formatters, docs): `go test -short ./...` is the gate; run `-tags=integration` too if Docker is up.
     - All tests must pass.
  3. Only then `git commit`. Do not commit on red or skip the review step.
- Commit format: `<type>: <description>` (feat, fix, refactor, docs, test, chore, perf, ci). No Claude attribution footer (disabled globally).
- Migration files: numbered pairs `NNNNNN_name.up.sql` / `.down.sql` under `migrations/`. When you add one, call it out in the commit message — anyone pulling the branch must run `./scripts/migrate.sh up` before starting the server.
- New SQL queries go in `pkg/db/queries/*.sql` then regenerate via sqlc — do not hand-edit `pkg/db/generated`.
- Cross-platform: any new file touching FS/process behavior on the daemon needs both `_unix.go` and `_windows.go` variants.
