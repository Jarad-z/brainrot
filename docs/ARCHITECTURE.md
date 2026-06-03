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

## Deployment & security

- **TLS is terminated in front of the server.** `cmd/server` listens with
  plaintext `ListenAndServe` on `:8080` and terminates no TLS itself. In any
  non-loopback deployment it **MUST** sit behind an HTTPS-terminating reverse
  proxy. The session cookie is a directly replayable bearer credential
  (`HttpOnly`, `SameSite=Lax`, 30-day TTL); over plaintext it is sniffable on
  any shared segment.
- **Session cookie `Secure` is config-driven and secure-by-default** (SEC-3).
  The `Secure` attribute defaults to `true`; set `SESSION_COOKIE_SECURE=false`
  **only** for local plaintext-HTTP dev (the desktop / dev-proxy stack on
  `localhost`), otherwise browsers drop the `Secure` cookie over `http://` and
  every authed request 401s. Never run a real deployment with
  `SESSION_COOKIE_SECURE=false`.

## Read order

1. The spec sections 1-3 (architecture + schema)
2. `cmd/server/main.go` for wiring
3. `internal/service/auth.go` then any service of interest
4. `internal/daemon/daemon.go` then `runner.go`
5. `internal/daemon/backend/claude/claude.go`
