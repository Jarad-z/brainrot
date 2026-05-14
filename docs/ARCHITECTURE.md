# Architecture

This document is a 1-page reading guide. The authoritative description is in:

- `docs/superpowers/specs/2026-05-13-brainrot-ai-workspace-design.md`

## Components

- `cmd/server`: HTTPS API + WebSocket fanout for browsers and daemons
- `cmd/daemon`: long-lived local process; spawns `claude` CLI subprocesses; streams JSON back
- `internal/service`: business logic, RBAC, transactional flows
- `internal/handler`: HTTP/WS adapters; no business logic
- `internal/events`: in-memory pubsub bus
- `internal/realtime`: browser WS hub
- `internal/daemonws`: daemon WS hub
- `internal/blob`: file storage abstraction (localfs default)
- `pkg/protocol`: shared DTOs for daemon-server
- `pkg/db`: sqlc-generated PostgreSQL access

## Read order

1. The spec sections 1-3 (architecture + schema)
2. `cmd/server/main.go` for wiring
3. `internal/service/auth.go` then any service of interest
4. `internal/daemon/daemon.go` then `runner.go`
5. `internal/daemon/backend/claude/claude.go`
