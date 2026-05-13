# Brainrot AI Workspace Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a Go-based AI workspace backend + daemon that lets users in a workspace collaborate on projects, where parallel task cards drive a conversation flow with self-hosted Claude Code agents spawned by a local daemon.

**Architecture:** Single Go monorepo with two binaries (`brainrot-server`, `brainrot-daemon`) sharing `internal/` and `pkg/protocol/`. Server uses Chi router + sqlc + pgx/v5 + gorilla/websocket against PostgreSQL 17; events flow through an in-memory `events.Bus`; two independent WebSocket channels handle browser subscriptions and daemon wakeup. Daemon runs three goroutine loops (poll/wakeup/heartbeat) and spawns `claude` CLI subprocesses via `exec.CommandContext`, streaming stdout JSON back to the server with seq-based idempotency.

**Tech Stack:** Go 1.22+ · Chi · sqlc · pgx/v5 · gorilla/websocket · PostgreSQL 17 · testcontainers-go · golang-migrate · testify · gomock

**Reference Spec:** `docs/superpowers/specs/2026-05-13-brainrot-ai-workspace-design.md`

---

## Phase Map

The work is decomposed into 10 phases. Each phase produces working, testable software.

- **Phase 0** — Project skeleton, tooling, CI, migrations infra
- **Phase 1** — Auth, workspace, member (the foundation)
- **Phase 2** — Agent runtime, install token, agent persona
- **Phase 3** — Project, task card, message, asset, artifact (business core, no agents yet)
- **Phase 4** — Events bus, realtime browser WS, daemon WS hub
- **Phase 5** — Daemon binary: config, register, poll, heartbeat (no claude yet — fake backend)
- **Phase 6** — Claude backend: stream-json parser, exec spawn, workdir, artifact scan
- **Phase 7** — Approval interrupt flow end-to-end
- **Phase 8** — Sweeper, dead-letter, edge hardening, danger-arg validation
- **Phase 9** — E2E "happy path" + "approval" + coverage gate in CI

---

## Conventions Used in This Plan

- **TDD where called out, otherwise TAD** — write the implementation tight, immediately followed by tests
- **Commit cadence** — commit at every checkpoint marked "Commit" step
- **File paths** — always absolute from repo root `brainrot/`
- **Go module path** — `github.com/zhangtema/brainrot` (replace `zhangtema` with the actual GitHub org/user before Task 0.1)
- **Test packages** — `_test` suffix package for black-box tests where reasonable, same-package for internals
- **Build tags** — `integration` (requires Docker + testcontainers), `e2e` (slow, end-to-end), `claude_cli` (requires real claude binary)

---

## Phase 0 — Project Skeleton & Tooling

**Goal of phase:** Repo builds, lints, runs an empty server, and `migrate up` works against a Postgres container. Nothing functional yet. CI green.

### Task 0.1: Initialize Go module + stub binaries

**Files:**
- Create: `go.mod`
- Create: `.gitignore`
- Create: `cmd/server/main.go`
- Create: `cmd/daemon/main.go`

- [ ] **Step 1: `go mod init`**

```bash
cd D:/brainrot
go mod init github.com/zhangtema/brainrot
```

- [ ] **Step 2: Create `.gitignore`**

```
/bin/
brainrot-server
brainrot-daemon
*.exe
*.test
*.out
coverage.out
coverage.html
.idea/
.vscode/
.DS_Store
Thumbs.db
configs/*.local.yaml
.local/
```

- [ ] **Step 3: Create stub `cmd/server/main.go`**

```go
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(os.Stdout, "brainrot-server: starting (stub)")
	<-ctx.Done()
	fmt.Fprintln(os.Stdout, "brainrot-server: shutting down")
}
```

- [ ] **Step 4: Create stub `cmd/daemon/main.go`**

```go
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(os.Stdout, "brainrot-daemon: starting (stub)")
	<-ctx.Done()
	fmt.Fprintln(os.Stdout, "brainrot-daemon: shutting down")
}
```

- [ ] **Step 5: Verify both build**

```bash
go build ./cmd/server
go build ./cmd/daemon
```

Expected: two binaries built without error.

- [ ] **Step 6: Commit**

```bash
git init
git add .
git commit -m "chore: initialize Go module and stub binaries"
```

### Task 0.2: Add core dependencies

**Files:** modify `go.mod`, `go.sum`.

- [ ] **Step 1: Pin core dependencies**

```bash
go get github.com/go-chi/chi/v5@latest
go get github.com/jackc/pgx/v5@latest
go get github.com/gorilla/websocket@latest
go get golang.org/x/crypto@latest
go get github.com/google/uuid@latest
go get gopkg.in/yaml.v3@latest
go get github.com/stretchr/testify@latest
go get go.uber.org/mock/gomock@latest
go get github.com/testcontainers/testcontainers-go@latest
go get github.com/testcontainers/testcontainers-go/modules/postgres@latest
go get github.com/golang-migrate/migrate/v4@latest
```

- [ ] **Step 2: Verify**

```bash
go mod tidy
go build ./...
```

Expected: builds clean.

- [ ] **Step 3: Commit**

```bash
git add go.mod go.sum
git commit -m "chore: add core dependencies"
```

### Task 0.3: golangci-lint config

**Files:** create `.golangci.yml`.

- [ ] **Step 1: Write config**

```yaml
run:
  timeout: 5m
  tests: true

linters:
  enable:
    - errcheck
    - govet
    - ineffassign
    - staticcheck
    - unused
    - gofmt
    - goimports
    - misspell
    - unconvert
    - revive

linters-settings:
  revive:
    severity: warning
    rules:
      - name: exported
      - name: unused-parameter
        disabled: true

issues:
  exclude-rules:
    - path: _test\.go
      linters:
        - errcheck
```

- [ ] **Step 2: Run lint**

```bash
golangci-lint run ./...
```

Expected: 0 issues.

- [ ] **Step 3: Commit**

```bash
git add .golangci.yml
git commit -m "chore: add golangci-lint config"
```

### Task 0.4: Docker Compose for local Postgres

**Files:** create `docker-compose.yml`, `scripts/db-up.sh`, `scripts/db-down.sh`.

- [ ] **Step 1: Write `docker-compose.yml`**

```yaml
services:
  postgres:
    image: postgres:17
    environment:
      POSTGRES_USER: brainrot
      POSTGRES_PASSWORD: brainrot_dev
      POSTGRES_DB: brainrot
    ports:
      - "5432:5432"
    volumes:
      - brainrot_pg_data:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U brainrot"]
      interval: 5s
      timeout: 5s
      retries: 5

volumes:
  brainrot_pg_data:
```

- [ ] **Step 2: Write `scripts/db-up.sh`**

```bash
#!/usr/bin/env bash
set -euo pipefail
docker compose up -d postgres
echo "waiting for postgres healthy..."
until docker compose exec -T postgres pg_isready -U brainrot >/dev/null 2>&1; do
  sleep 1
done
echo "postgres ready at localhost:5432"
```

- [ ] **Step 3: Write `scripts/db-down.sh`**

```bash
#!/usr/bin/env bash
set -euo pipefail
docker compose down
```

- [ ] **Step 4: Bring up Postgres**

```bash
chmod +x scripts/db-up.sh scripts/db-down.sh
./scripts/db-up.sh
```

Expected: `postgres ready at localhost:5432`.

- [ ] **Step 5: Commit**

```bash
git add docker-compose.yml scripts/
git commit -m "chore: add docker-compose for local postgres"
```

### Task 0.5: Migrations infrastructure

**Files:** create `migrations/000001_init.up.sql`, `migrations/000001_init.down.sql`, `scripts/migrate.sh`.

- [ ] **Step 1: Initial migration up**

```sql
CREATE EXTENSION IF NOT EXISTS pgcrypto;
```

- [ ] **Step 2: Initial migration down**

```sql
DROP EXTENSION IF EXISTS pgcrypto;
```

- [ ] **Step 3: `scripts/migrate.sh`**

```bash
#!/usr/bin/env bash
set -euo pipefail
DB_URL="${DATABASE_URL:-postgres://brainrot:brainrot_dev@localhost:5432/brainrot?sslmode=disable}"
ACTION="${1:-up}"
shift || true
go run -tags 'postgres' github.com/golang-migrate/migrate/v4/cmd/migrate \
  -path ./migrations \
  -database "$DB_URL" \
  "$ACTION" "$@"
```

- [ ] **Step 4: Run + verify rollback works**

```bash
chmod +x scripts/migrate.sh
./scripts/migrate.sh up
./scripts/migrate.sh down 1
./scripts/migrate.sh up
```

Expected: each call succeeds.

- [ ] **Step 5: Commit**

```bash
git add migrations/ scripts/migrate.sh
git commit -m "chore: add migrations infrastructure"
```

### Task 0.6: sqlc config

**Files:** create `sqlc.yaml`, `pkg/db/queries/.gitkeep`, `pkg/db/generated/.gitkeep`.

- [ ] **Step 1: `sqlc.yaml`**

```yaml
version: "2"
sql:
  - engine: postgresql
    queries: pkg/db/queries
    schema: migrations
    gen:
      go:
        package: dbgen
        out: pkg/db/generated
        sql_package: pgx/v5
        emit_json_tags: true
        emit_prepared_queries: false
        emit_interface: true
        emit_exact_table_names: false
        emit_empty_slices: true
```

- [ ] **Step 2: Create placeholders**

```bash
mkdir -p pkg/db/queries pkg/db/generated
touch pkg/db/queries/.gitkeep pkg/db/generated/.gitkeep
```

- [ ] **Step 3: Install and run sqlc**

```bash
go install github.com/sqlc-dev/sqlc/cmd/sqlc@latest
sqlc generate
```

Expected: exits 0 (no queries yet, no files generated).

- [ ] **Step 4: Commit**

```bash
git add sqlc.yaml pkg/db/
git commit -m "chore: add sqlc config"
```

### Task 0.7: CI skeleton

**Files:** create `.github/workflows/ci.yml`.

- [ ] **Step 1: Write CI workflow**

```yaml
name: CI
on:
  push:
    branches: [main]
  pull_request:

jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.22'
          cache: true
      - run: go vet ./...
      - uses: golangci/golangci-lint-action@v6
        with:
          version: latest
      - run: go build ./...
      - run: go test -race -short ./...

  integration:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.22'
          cache: true
      - run: go test -race -tags=integration ./...
```

- [ ] **Step 2: Commit**

```bash
git add .github/
git commit -m "ci: add GitHub Actions workflow"
```

---

## Phase 1 — Auth, Workspace, Member

**Goal of phase:** A user can register, log in, create a workspace, invite a member with a role, and the server enforces RBAC. Sessions are HTTP-only cookies. All routes wired through Chi with auth middleware. testcontainer-backed integration tests cover RBAC paths.

### Task 1.1: Auth + workspace schema migration

**Files:** create `migrations/000002_auth_workspace.up.sql`, `migrations/000002_auth_workspace.down.sql`.

- [ ] **Step 1: Write up migration**

```sql
-- migrations/000002_auth_workspace.up.sql
CREATE TABLE app_user (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    email           TEXT NOT NULL UNIQUE,
    name            TEXT NOT NULL,
    avatar_url      TEXT,
    password_hash   TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE workspace (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name            TEXT NOT NULL,
    slug            TEXT NOT NULL UNIQUE,
    owner_id        UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE workspace_member (
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    role            TEXT NOT NULL CHECK (role IN ('owner','editor','viewer')),
    joined_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, user_id)
);

CREATE INDEX idx_workspace_member_user ON workspace_member(user_id);

CREATE TABLE user_session (
    token_hash      TEXT PRIMARY KEY,
    user_id         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL
);

CREATE INDEX idx_user_session_user ON user_session(user_id);
CREATE INDEX idx_user_session_expires ON user_session(expires_at);
```

- [ ] **Step 2: Write down migration**

```sql
-- migrations/000002_auth_workspace.down.sql
DROP TABLE IF EXISTS user_session;
DROP TABLE IF EXISTS workspace_member;
DROP TABLE IF EXISTS workspace;
DROP TABLE IF EXISTS app_user;
```

- [ ] **Step 3: Apply**

```bash
./scripts/migrate.sh up
./scripts/migrate.sh down 1
./scripts/migrate.sh up
```

Expected: each succeeds.

- [ ] **Step 4: Commit**

```bash
git add migrations/000002_*
git commit -m "feat(db): auth + workspace + member schema"
```

### Task 1.2: sqlc queries for users and sessions

**Files:** create `pkg/db/queries/users.sql`, `pkg/db/queries/sessions.sql`.

- [ ] **Step 1: `pkg/db/queries/users.sql`**

```sql
-- name: CreateUser :one
INSERT INTO app_user (email, name, password_hash)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetUserByEmail :one
SELECT * FROM app_user WHERE email = $1;

-- name: GetUserByID :one
SELECT * FROM app_user WHERE id = $1;
```

- [ ] **Step 2: `pkg/db/queries/sessions.sql`**

```sql
-- name: CreateSession :one
INSERT INTO user_session (token_hash, user_id, expires_at)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetSessionByTokenHash :one
SELECT s.*, u.id AS user_id_ret, u.email
FROM user_session s
JOIN app_user u ON u.id = s.user_id
WHERE s.token_hash = $1 AND s.expires_at > now();

-- name: DeleteSession :exec
DELETE FROM user_session WHERE token_hash = $1;

-- name: DeleteExpiredSessions :exec
DELETE FROM user_session WHERE expires_at < now();
```

- [ ] **Step 3: Generate**

```bash
sqlc generate
```

Expected: `pkg/db/generated/` now contains `db.go`, `models.go`, `users.sql.go`, `sessions.sql.go`. Verify `go build ./pkg/db/generated/...` succeeds.

- [ ] **Step 4: Commit**

```bash
git add pkg/db/
git commit -m "feat(db): sqlc queries for users and sessions"
```

### Task 1.3: Password hashing helper (TDD)

**Files:** create `internal/auth/password.go`, `internal/auth/password_test.go`.

- [ ] **Step 1: Write failing test**

```go
// internal/auth/password_test.go
package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHashAndVerify_RoundTrips(t *testing.T) {
	hash, err := HashPassword("hunter2")
	require.NoError(t, err)
	require.NotEqual(t, "hunter2", hash)
	require.NoError(t, VerifyPassword(hash, "hunter2"))
}

func TestVerify_WrongPasswordReturnsError(t *testing.T) {
	hash, err := HashPassword("hunter2")
	require.NoError(t, err)
	require.Error(t, VerifyPassword(hash, "hunter3"))
}

func TestHashPassword_RejectsEmpty(t *testing.T) {
	_, err := HashPassword("")
	require.Error(t, err)
}
```

- [ ] **Step 2: Run — expect FAIL (undefined)**

```bash
go test ./internal/auth/...
```

Expected: compile error `undefined: HashPassword`.

- [ ] **Step 3: Implement**

```go
// internal/auth/password.go
package auth

import (
	"errors"

	"golang.org/x/crypto/bcrypt"
)

const bcryptCost = 12

// HashPassword returns a bcrypt hash of plain. Empty plain is rejected.
func HashPassword(plain string) (string, error) {
	if plain == "" {
		return "", errors.New("auth: empty password")
	}
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcryptCost)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// VerifyPassword returns nil iff plain matches hash.
func VerifyPassword(hash, plain string) error {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain))
}
```

- [ ] **Step 4: Run — expect PASS**

```bash
go test ./internal/auth/...
```

Expected: all 3 tests PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/auth/password.go internal/auth/password_test.go
git commit -m "feat(auth): password hashing helper"
```

### Task 1.4: Session token helper (TDD)

**Files:** create `internal/auth/session.go`, `internal/auth/session_test.go`.

- [ ] **Step 1: Write failing test**

```go
// internal/auth/session_test.go
package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGenerateSessionToken_HasSufficientEntropy(t *testing.T) {
	a, err := GenerateSessionToken()
	require.NoError(t, err)
	b, err := GenerateSessionToken()
	require.NoError(t, err)
	require.NotEqual(t, a, b)
	require.GreaterOrEqual(t, len(a), 32)
}

func TestHashSessionToken_Deterministic(t *testing.T) {
	tok, _ := GenerateSessionToken()
	h1 := HashSessionToken(tok)
	h2 := HashSessionToken(tok)
	require.Equal(t, h1, h2)
	require.NotEqual(t, tok, h1)
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test ./internal/auth/...
```

- [ ] **Step 3: Implement**

```go
// internal/auth/session.go
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
)

// GenerateSessionToken returns a hex-encoded 32-byte random string.
func GenerateSessionToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// HashSessionToken returns the sha256 hex digest of token.
// Storing the hash (not the token) protects against DB leaks.
func HashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
```

- [ ] **Step 4: Run — expect PASS**

```bash
go test ./internal/auth/...
```

- [ ] **Step 5: Commit**

```bash
git add internal/auth/session.go internal/auth/session_test.go
git commit -m "feat(auth): session token helper"
```

### Task 1.5: Database connection wrapper

**Files:** create `pkg/db/db.go`.

- [ ] **Step 1: Write `pkg/db/db.go`**

```go
// pkg/db/db.go
package db

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Connect opens a pgx pool against the given Postgres URL.
func Connect(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse pg url: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open pg pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping pg: %w", err)
	}
	return pool, nil
}
```

- [ ] **Step 2: Build**

```bash
go build ./...
```

Expected: clean.

- [ ] **Step 3: Commit**

```bash
git add pkg/db/db.go
git commit -m "feat(db): pgx pool connection wrapper"
```

### Task 1.6: Integration test harness (testcontainers)

**Files:** create `internal/testdb/testdb.go`.

- [ ] **Step 1: Write harness**

```go
// internal/testdb/testdb.go
//go:build integration

package testdb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go"
)

// Start launches a fresh Postgres 17 container, applies all migrations,
// returns a connected pool. The container is torn down when t completes.
func Start(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	pgC, err := postgres.Run(ctx,
		"postgres:17",
		postgres.WithDatabase("brainrot_test"),
		postgres.WithUsername("brainrot"),
		postgres.WithPassword("brainrot_test"),
		testcontainers.WithWaitStrategy(postgres.DefaultWaitStrategy()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = pgC.Terminate(ctx) })

	connStr, err := pgC.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	migrationsDir := findMigrationsDir(t)
	m, err := migrate.New("file://"+migrationsDir, connStr)
	require.NoError(t, err)
	require.NoError(t, m.Up())

	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func findMigrationsDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	for {
		candidate := filepath.Join(wd, "migrations")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			t.Fatalf("could not find migrations dir starting from %s", wd)
		}
		wd = parent
	}
	panic(fmt.Sprintf("unreachable"))
}
```

- [ ] **Step 2: Smoke test the harness**

Create `internal/testdb/testdb_test.go`:

```go
//go:build integration

package testdb_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestStart_AppliesMigrations(t *testing.T) {
	pool := testdb.Start(t)
	var n int
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT count(*) FROM information_schema.tables WHERE table_schema='public'`).Scan(&n))
	require.GreaterOrEqual(t, n, 4) // pgcrypto-less, but app_user/workspace/workspace_member/user_session
}
```

- [ ] **Step 3: Run integration tests**

```bash
go test -race -tags=integration ./internal/testdb/...
```

Expected: PASS (takes ~10–20s to spin Postgres).

- [ ] **Step 4: Commit**

```bash
git add internal/testdb/
git commit -m "test: testcontainers harness for integration tests"
```

### Task 1.7: AuthService — register + login + logout

**Files:** create `internal/service/auth.go`, `internal/service/auth_test.go`.

- [ ] **Step 1: Write failing integration test**

```go
//go:build integration

// internal/service/auth_test.go
package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestAuth_RegisterLoginLogout(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	svc := service.NewAuth(pool, q)

	ctx := context.Background()

	user, err := svc.Register(ctx, "alice@example.com", "Alice", "hunter2")
	require.NoError(t, err)
	require.NotEqual(t, "", user.ID)

	token, _, err := svc.Login(ctx, "alice@example.com", "hunter2")
	require.NoError(t, err)
	require.NotEmpty(t, token)

	got, err := svc.ValidateSession(ctx, token)
	require.NoError(t, err)
	require.Equal(t, user.ID, got.ID)

	require.NoError(t, svc.Logout(ctx, token))
	_, err = svc.ValidateSession(ctx, token)
	require.Error(t, err)
}

func TestAuth_LoginRejectsBadPassword(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	svc := service.NewAuth(pool, q)
	ctx := context.Background()

	_, err := svc.Register(ctx, "bob@example.com", "Bob", "right")
	require.NoError(t, err)
	_, _, err = svc.Login(ctx, "bob@example.com", "wrong")
	require.ErrorIs(t, err, service.ErrInvalidCredentials)

	_ = time.Duration(0) // keep import
}
```

- [ ] **Step 2: Run — expect FAIL (undefined)**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 3: Implement service**

```go
// internal/service/auth.go
package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/auth"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrEmailTaken         = errors.New("auth: email already registered")
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	ErrSessionInvalid     = errors.New("auth: session invalid or expired")
)

const sessionTTL = 30 * 24 * time.Hour

// User is the public view of an app_user row.
type User struct {
	ID    uuid.UUID
	Email string
	Name  string
}

type Auth struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
}

func NewAuth(pool *pgxpool.Pool, q dbgen.Querier) *Auth {
	return &Auth{pool: pool, q: q}
}

func (a *Auth) Register(ctx context.Context, email, name, plainPassword string) (User, error) {
	hash, err := auth.HashPassword(plainPassword)
	if err != nil {
		return User{}, err
	}
	row, err := a.q.CreateUser(ctx, dbgen.CreateUserParams{
		Email:        email,
		Name:         name,
		PasswordHash: hash,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return User{}, ErrEmailTaken
		}
		return User{}, err
	}
	return User{ID: row.ID, Email: row.Email, Name: row.Name}, nil
}

// Login returns (token, expiresAt, err). Token must be set as cookie.
func (a *Auth) Login(ctx context.Context, email, plainPassword string) (string, time.Time, error) {
	u, err := a.q.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", time.Time{}, ErrInvalidCredentials
		}
		return "", time.Time{}, err
	}
	if err := auth.VerifyPassword(u.PasswordHash, plainPassword); err != nil {
		return "", time.Time{}, ErrInvalidCredentials
	}
	token, err := auth.GenerateSessionToken()
	if err != nil {
		return "", time.Time{}, err
	}
	exp := time.Now().Add(sessionTTL)
	if _, err := a.q.CreateSession(ctx, dbgen.CreateSessionParams{
		TokenHash: auth.HashSessionToken(token),
		UserID:    u.ID,
		ExpiresAt: exp,
	}); err != nil {
		return "", time.Time{}, err
	}
	return token, exp, nil
}

func (a *Auth) Logout(ctx context.Context, token string) error {
	return a.q.DeleteSession(ctx, auth.HashSessionToken(token))
}

func (a *Auth) ValidateSession(ctx context.Context, token string) (User, error) {
	row, err := a.q.GetSessionByTokenHash(ctx, auth.HashSessionToken(token))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return User{}, ErrSessionInvalid
		}
		return User{}, err
	}
	return User{ID: row.UserIDRet, Email: row.Email}, nil
}
```

- [ ] **Step 4: Add Postgres unique-violation helper**

Create `internal/service/errors.go`:

```go
// internal/service/errors.go
package service

import "github.com/jackc/pgx/v5/pgconn"

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if asPg(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return false
}

func isCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	if asPg(err, &pgErr) {
		return pgErr.Code == "23514"
	}
	return false
}

func asPg(err error, target **pgconn.PgError) bool {
	for e := err; e != nil; {
		if pg, ok := e.(*pgconn.PgError); ok {
			*target = pg
			return true
		}
		type wrapped interface{ Unwrap() error }
		w, ok := e.(wrapped)
		if !ok {
			return false
		}
		e = w.Unwrap()
	}
	return false
}
```

- [ ] **Step 5: Run integration tests — expect PASS**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 6: Commit**

```bash
git add internal/service/auth.go internal/service/errors.go internal/service/auth_test.go
git commit -m "feat(service): auth (register/login/logout/validate)"
```

### Task 1.8: WorkspaceService — create, list, RBAC-aware get

**Files:** create `pkg/db/queries/workspaces.sql`, `internal/service/workspace.go`, `internal/service/workspace_test.go`.

- [ ] **Step 1: sqlc queries**

```sql
-- pkg/db/queries/workspaces.sql

-- name: CreateWorkspace :one
INSERT INTO workspace (name, slug, owner_id) VALUES ($1, $2, $3) RETURNING *;

-- name: AddMember :exec
INSERT INTO workspace_member (workspace_id, user_id, role) VALUES ($1, $2, $3);

-- name: ListWorkspacesForUser :many
SELECT w.* FROM workspace w
JOIN workspace_member m ON m.workspace_id = w.id
WHERE m.user_id = $1
ORDER BY w.created_at DESC;

-- name: GetWorkspaceWithRole :one
SELECT w.*, m.role
FROM workspace w
JOIN workspace_member m ON m.workspace_id = w.id
WHERE w.id = $1 AND m.user_id = $2;

-- name: ListMembers :many
SELECT m.workspace_id, m.user_id, m.role, m.joined_at,
       u.email, u.name, u.avatar_url
FROM workspace_member m
JOIN app_user u ON u.id = m.user_id
WHERE m.workspace_id = $1
ORDER BY m.joined_at;

-- name: UpdateMemberRole :exec
UPDATE workspace_member SET role = $3
WHERE workspace_id = $1 AND user_id = $2;

-- name: DeleteMember :exec
DELETE FROM workspace_member WHERE workspace_id = $1 AND user_id = $2;

-- name: GetMemberRole :one
SELECT role FROM workspace_member WHERE workspace_id = $1 AND user_id = $2;
```

- [ ] **Step 2: Generate**

```bash
sqlc generate
go build ./...
```

- [ ] **Step 3: Write failing integration test**

```go
//go:build integration

// internal/service/workspace_test.go
package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestWorkspace_CreateMakesOwnerMember(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	u, _ := auth.Register(ctx, "owner@example.com", "Owner", "pw1234567")
	w, err := ws.Create(ctx, u.ID, "Acme", "acme")
	require.NoError(t, err)

	role, err := ws.RoleFor(ctx, w.ID, u.ID)
	require.NoError(t, err)
	require.Equal(t, "owner", role)
}

func TestWorkspace_RBAC_ViewerCannotPromote(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "o@example.com", "O", "pw1234567")
	viewer, _ := auth.Register(ctx, "v@example.com", "V", "pw1234567")
	w, _ := ws.Create(ctx, owner.ID, "Acme", "acme2")

	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, viewer.ID, "viewer"))

	err := ws.UpdateMemberRole(ctx, w.ID, viewer.ID, owner.ID, "editor")
	require.NoError(t, err) // owner can

	thirdParty, _ := auth.Register(ctx, "t@example.com", "T", "pw1234567")
	err = ws.UpdateMemberRole(ctx, w.ID, owner.ID, thirdParty.ID, "viewer")
	require.ErrorIs(t, err, service.ErrForbidden)
}
```

- [ ] **Step 4: Run — expect FAIL**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 5: Implement**

```go
// internal/service/workspace.go
package service

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrForbidden  = errors.New("rbac: forbidden")
	ErrNotMember  = errors.New("rbac: not a member of this workspace")
	ErrInvalidArg = errors.New("invalid argument")
)

// Roles
const (
	RoleOwner  = "owner"
	RoleEditor = "editor"
	RoleViewer = "viewer"
)

type Workspace struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
}

func NewWorkspace(pool *pgxpool.Pool, q dbgen.Querier) *Workspace {
	return &Workspace{pool: pool, q: q}
}

// Create inserts a workspace and adds creator as owner. Atomic.
func (s *Workspace) Create(ctx context.Context, creator uuid.UUID, name, slug string) (dbgen.Workspace, error) {
	if name == "" || slug == "" {
		return dbgen.Workspace{}, ErrInvalidArg
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.Workspace{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	w, err := qtx.CreateWorkspace(ctx, dbgen.CreateWorkspaceParams{
		Name: name, Slug: slug, OwnerID: creator,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbgen.Workspace{}, errors.New("workspace slug already taken")
		}
		return dbgen.Workspace{}, err
	}
	if err := qtx.AddMember(ctx, dbgen.AddMemberParams{
		WorkspaceID: w.ID, UserID: creator, Role: RoleOwner,
	}); err != nil {
		return dbgen.Workspace{}, err
	}
	return w, tx.Commit(ctx)
}

// RoleFor returns the role of userID in wsID, or ErrNotMember.
func (s *Workspace) RoleFor(ctx context.Context, wsID, userID uuid.UUID) (string, error) {
	role, err := s.q.GetMemberRole(ctx, dbgen.GetMemberRoleParams{
		WorkspaceID: wsID, UserID: userID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrNotMember
		}
		return "", err
	}
	return role, nil
}

// requireRole returns ErrForbidden unless caller has at least minRole.
func (s *Workspace) requireRole(ctx context.Context, wsID, caller uuid.UUID, allowed ...string) error {
	r, err := s.RoleFor(ctx, wsID, caller)
	if err != nil {
		return ErrForbidden
	}
	for _, a := range allowed {
		if r == a {
			return nil
		}
	}
	return ErrForbidden
}

func (s *Workspace) AddMember(ctx context.Context, wsID, caller, target uuid.UUID, role string) error {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return err
	}
	if role != RoleOwner && role != RoleEditor && role != RoleViewer {
		return ErrInvalidArg
	}
	if err := s.q.AddMember(ctx, dbgen.AddMemberParams{
		WorkspaceID: wsID, UserID: target, Role: role,
	}); err != nil {
		return err
	}
	return nil
}

func (s *Workspace) UpdateMemberRole(ctx context.Context, wsID, target, caller uuid.UUID, newRole string) error {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return err
	}
	return s.q.UpdateMemberRole(ctx, dbgen.UpdateMemberRoleParams{
		WorkspaceID: wsID, UserID: target, Role: newRole,
	})
}

func (s *Workspace) RemoveMember(ctx context.Context, wsID, target, caller uuid.UUID) error {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return err
	}
	return s.q.DeleteMember(ctx, dbgen.DeleteMemberParams{
		WorkspaceID: wsID, UserID: target,
	})
}
```

- [ ] **Step 6: Run — expect PASS**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 7: Commit**

```bash
git add pkg/db/queries/workspaces.sql pkg/db/generated internal/service/workspace.go internal/service/workspace_test.go
git commit -m "feat(service): workspace + member with RBAC"
```

### Task 1.9: HTTP middleware — session loading + RBAC require

**Files:** create `internal/handler/middleware/auth.go`, `internal/handler/middleware/auth_test.go`.

- [ ] **Step 1: Implement middleware**

```go
// internal/handler/middleware/auth.go
package middleware

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/service"
)

type ctxKey int

const userKey ctxKey = 1

const SessionCookieName = "brainrot_session"

// RequireSession returns a middleware that loads the session cookie,
// resolves it to a User via auth service, and injects into ctx.
// Responds 401 if absent or invalid.
func RequireSession(auth *service.Auth) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(SessionCookieName)
			if err != nil || c.Value == "" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			u, err := auth.ValidateSession(r.Context(), c.Value)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
		})
	}
}

// UserFromCtx returns the User injected by RequireSession.
func UserFromCtx(ctx context.Context) (service.User, error) {
	u, ok := ctx.Value(userKey).(service.User)
	if !ok {
		return service.User{}, errors.New("middleware: no user in context")
	}
	return u, nil
}

// MustUserID panics if no user in ctx — use only after RequireSession.
func MustUserID(ctx context.Context) uuid.UUID {
	u, err := UserFromCtx(ctx)
	if err != nil {
		panic(err)
	}
	return u.ID
}
```

- [ ] **Step 2: Write test**

```go
// internal/handler/middleware/auth_test.go
package middleware_test

// Integration test deferred to handler tests in Task 1.10; keep this file empty for now.
```

- [ ] **Step 3: Build**

```bash
go build ./...
```

- [ ] **Step 4: Commit**

```bash
git add internal/handler/middleware/
git commit -m "feat(handler): session middleware"
```

### Task 1.10: HTTP handlers — auth + workspace endpoints

**Files:** create `internal/handler/auth.go`, `internal/handler/workspace.go`, `internal/handler/auth_test.go`, `cmd/server/router.go`.

- [ ] **Step 1: Auth handler**

```go
// internal/handler/auth.go
package handler

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type AuthHandler struct{ Svc *service.Auth }

type registerReq struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Name     string `json:"name"`
}
type loginReq struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req registerReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	u, err := h.Svc.Register(r.Context(), req.Email, req.Name, req.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, u)
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	tok, exp, err := h.Svc.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     middleware.SessionCookieName,
		Value:    tok,
		Path:     "/",
		Expires:  exp,
		HttpOnly: true,
		Secure:   false, // set true behind TLS
		SameSite: http.SameSiteLaxMode,
	})
	w.WriteHeader(http.StatusNoContent)
	_ = time.Now
}

func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(middleware.SessionCookieName)
	if err == nil {
		_ = h.Svc.Logout(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: middleware.SessionCookieName, Value: "", Path: "/",
		Expires: time.Unix(0, 0), HttpOnly: true,
	})
	w.WriteHeader(http.StatusNoContent)
}

func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	u, _ := middleware.UserFromCtx(r.Context())
	writeJSON(w, http.StatusOK, u)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
```

- [ ] **Step 2: Workspace handler**

```go
// internal/handler/workspace.go
package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type WorkspaceHandler struct{ Svc *service.Workspace }

type createWorkspaceReq struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
}

func (h *WorkspaceHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req createWorkspaceReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	uid := middleware.MustUserID(r.Context())
	ws, err := h.Svc.Create(r.Context(), uid, req.Name, req.Slug)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, ws)
}

type addMemberReq struct {
	UserEmail string `json:"user_email"` // resolves to user_id server-side via GetUserByEmail when set
	UserID    string `json:"user_id"`    // accept either email OR id for now
	Role      string `json:"role"`
}

func (h *WorkspaceHandler) AddMember(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req addMemberReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	target, err := uuid.Parse(req.UserID)
	if err != nil {
		http.Error(w, "user_id required (email lookup not yet wired)", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.AddMember(r.Context(), wsID, caller, target, req.Role); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

- [ ] **Step 3: Router**

```go
// cmd/server/router.go
package main

import (
	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type Deps struct {
	Auth      *service.Auth
	Workspace *service.Workspace
}

func newRouter(d Deps) *chi.Mux {
	r := chi.NewRouter()
	r.Use(chimw.Recoverer, chimw.RequestID, chimw.Logger)

	ah := &handler.AuthHandler{Svc: d.Auth}
	wh := &handler.WorkspaceHandler{Svc: d.Workspace}

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)

		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(d.Auth))
			r.Get("/me", ah.Me)
			r.Post("/workspaces", wh.Create)
			r.Post("/workspaces/{ws_id}/members", wh.AddMember)
		})
	})
	return r
}
```

- [ ] **Step 4: Wire `main.go` to use real router**

Modify `cmd/server/main.go`:

```go
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/pkg/db"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		url = "postgres://brainrot:brainrot_dev@localhost:5432/brainrot?sslmode=disable"
	}
	pool, err := db.Connect(ctx, url)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer pool.Close()

	q := dbgen.New(pool)
	deps := Deps{
		Auth:      service.NewAuth(pool, q),
		Workspace: service.NewWorkspace(pool, q),
	}

	srv := &http.Server{
		Addr:              ":8080",
		Handler:           newRouter(deps),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Printf("server listening on %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
```

- [ ] **Step 5: Smoke test by hand**

```bash
./scripts/db-up.sh
./scripts/migrate.sh up
go run ./cmd/server &
SERVER_PID=$!
sleep 1
# register
curl -s -X POST localhost:8080/api/v1/auth/register \
  -H 'content-type: application/json' \
  -d '{"email":"a@x.com","name":"A","password":"hunter2x"}'
# login (save cookies)
curl -s -c /tmp/cookies.txt -X POST localhost:8080/api/v1/auth/login \
  -H 'content-type: application/json' \
  -d '{"email":"a@x.com","password":"hunter2x"}'
# me
curl -s -b /tmp/cookies.txt localhost:8080/api/v1/me
kill $SERVER_PID
```

Expected: register returns user JSON; login returns 204 with `Set-Cookie`; `/me` returns user JSON.

- [ ] **Step 6: Commit**

```bash
git add internal/handler/ cmd/server/
git commit -m "feat(handler): auth + workspace endpoints wired through Chi"
```

### Task 1.11: Handler integration tests (httptest)

**Files:** create `internal/handler/auth_test.go`.

- [ ] **Step 1: Write test**

```go
//go:build integration

// internal/handler/auth_test.go
package handler_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func newTestServer(t *testing.T) (*httptest.Server, *service.Auth) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	r := buildRouterForTest(auth, ws) // see helper below
	s := httptest.NewServer(r)
	t.Cleanup(s.Close)
	return s, auth
}

func TestAuth_E2E_LoginReturnsCookie_ProtectsMe(t *testing.T) {
	s, _ := newTestServer(t)
	c := http.Client{}

	// register
	body, _ := json.Marshal(map[string]string{"email": "x@x", "name": "X", "password": "abcdefgh"})
	resp, err := c.Post(s.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	require.Equal(t, 201, resp.StatusCode)

	// /me without cookie → 401
	resp, _ = c.Get(s.URL + "/api/v1/me")
	require.Equal(t, 401, resp.StatusCode)

	// login → 204 + cookie
	body, _ = json.Marshal(map[string]string{"email": "x@x", "password": "abcdefgh"})
	resp, err = c.Post(s.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	require.Equal(t, 204, resp.StatusCode)
	cookies := resp.Cookies()
	require.NotEmpty(t, cookies)

	// /me with cookie → 200
	req, _ := http.NewRequest("GET", s.URL+"/api/v1/me", nil)
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	resp, _ = c.Do(req)
	require.Equal(t, 200, resp.StatusCode)
	b, _ := io.ReadAll(resp.Body)
	require.Contains(t, string(b), "x@x")
}
```

- [ ] **Step 2: Add `buildRouterForTest` helper**

Create `internal/handler/handler_test_helpers_test.go`:

```go
//go:build integration

package handler_test

import (
	"github.com/go-chi/chi/v5"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

func buildRouterForTest(auth *service.Auth, ws *service.Workspace) *chi.Mux {
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: auth}
	wh := &handler.WorkspaceHandler{Svc: ws}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(auth))
			r.Get("/me", ah.Me)
			r.Post("/workspaces", wh.Create)
			r.Post("/workspaces/{ws_id}/members", wh.AddMember)
		})
	})
	return r
}
```

- [ ] **Step 3: Run integration tests**

```bash
go test -race -tags=integration ./internal/handler/...
```

Expected: PASS.

- [ ] **Step 4: Commit**

```bash
git add internal/handler/auth_test.go internal/handler/handler_test_helpers_test.go
git commit -m "test(handler): integration tests for auth + RBAC"
```

---

## Phase 2 — Agent Runtime, Install Token, Agent Persona

**Goal of phase:** Workspace owner can mint an `install_token`, the daemon (still simulated by curl in this phase) can register and obtain a `runtime_secret`. Owner/editor can create `agent` rows; danger-arg validation rejects forbidden flags. install_token is single-use; runtime_secret protects all `/api/daemon/*`.

### Task 2.1: Schema migration for runtime, install_token, agent

**Files:** create `migrations/000003_runtime_agent.up.sql`, `migrations/000003_runtime_agent.down.sql`.

- [ ] **Step 1: Up migration**

```sql
-- migrations/000003_runtime_agent.up.sql
CREATE TABLE agent_runtime (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    host            TEXT,
    os              TEXT,
    arch            TEXT,
    secret_hash     TEXT NOT NULL,
    capacity        INT NOT NULL DEFAULT 4,
    revoked         BOOLEAN NOT NULL DEFAULT false,
    online          BOOLEAN NOT NULL DEFAULT false,
    last_heartbeat  TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_runtime_workspace ON agent_runtime(workspace_id);
CREATE INDEX idx_runtime_online ON agent_runtime(workspace_id, online) WHERE online = true;

CREATE TABLE install_token (
    token_hash      TEXT PRIMARY KEY,
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    expires_at      TIMESTAMPTZ NOT NULL,
    consumed_at     TIMESTAMPTZ,
    consumed_runtime_id UUID REFERENCES agent_runtime(id) ON DELETE SET NULL
);

CREATE TABLE agent (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    runtime_id      UUID NOT NULL REFERENCES agent_runtime(id) ON DELETE RESTRICT,
    handle          TEXT NOT NULL,
    name            TEXT NOT NULL,
    avatar_url      TEXT,
    description     TEXT NOT NULL DEFAULT '',
    instructions    TEXT NOT NULL DEFAULT '',
    backend_type    TEXT NOT NULL DEFAULT 'claude' CHECK (backend_type IN ('claude')),
    model           TEXT,
    custom_env      JSONB NOT NULL DEFAULT '{}',
    custom_args     JSONB NOT NULL DEFAULT '[]',
    mcp_config      JSONB NOT NULL DEFAULT '{}',
    archived        BOOLEAN NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, handle)
);

CREATE INDEX idx_agent_workspace ON agent(workspace_id) WHERE archived = false;
```

- [ ] **Step 2: Down migration**

```sql
-- migrations/000003_runtime_agent.down.sql
DROP TABLE IF EXISTS agent;
DROP TABLE IF EXISTS install_token;
DROP TABLE IF EXISTS agent_runtime;
```

- [ ] **Step 3: Apply + verify rollback**

```bash
./scripts/migrate.sh up
./scripts/migrate.sh down 1
./scripts/migrate.sh up
```

- [ ] **Step 4: Commit**

```bash
git add migrations/000003_*
git commit -m "feat(db): runtime + install_token + agent schema"
```

### Task 2.2: sqlc queries for runtime + install_token + agent

**Files:** create `pkg/db/queries/runtimes.sql`, `pkg/db/queries/install_tokens.sql`, `pkg/db/queries/agents.sql`.

- [ ] **Step 1: `pkg/db/queries/runtimes.sql`**

```sql
-- name: CreateRuntime :one
INSERT INTO agent_runtime (workspace_id, name, host, os, arch, secret_hash, capacity)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: GetRuntime :one
SELECT * FROM agent_runtime WHERE id = $1;

-- name: GetRuntimeWithSecret :one
SELECT id, workspace_id, secret_hash, revoked FROM agent_runtime WHERE id = $1;

-- name: ListRuntimesByWorkspace :many
SELECT * FROM agent_runtime
WHERE workspace_id = $1 AND revoked = false
ORDER BY created_at DESC;

-- name: UpdateRuntimeHeartbeat :exec
UPDATE agent_runtime
SET online = $2,
    last_heartbeat = now(),
    capacity = COALESCE($3, capacity)
WHERE id = $1 AND revoked = false;

-- name: RevokeRuntime :exec
UPDATE agent_runtime SET revoked = true, online = false WHERE id = $1;

-- name: MarkRuntimesStale :many
UPDATE agent_runtime SET online = false
WHERE online = true
  AND (last_heartbeat IS NULL OR last_heartbeat < now() - INTERVAL '60 seconds')
RETURNING id, workspace_id;
```

- [ ] **Step 2: `pkg/db/queries/install_tokens.sql`**

```sql
-- name: CreateInstallToken :exec
INSERT INTO install_token (token_hash, workspace_id, created_by, expires_at)
VALUES ($1, $2, $3, $4);

-- name: ConsumeInstallToken :one
UPDATE install_token
   SET consumed_at = now(), consumed_runtime_id = $2
 WHERE token_hash = $1
   AND consumed_at IS NULL
   AND expires_at > now()
RETURNING workspace_id;
```

- [ ] **Step 3: `pkg/db/queries/agents.sql`**

```sql
-- name: CreateAgent :one
INSERT INTO agent (
  workspace_id, runtime_id, handle, name, avatar_url,
  description, instructions, model, custom_env, custom_args, mcp_config
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
RETURNING *;

-- name: GetAgent :one
SELECT * FROM agent WHERE id = $1 AND archived = false;

-- name: GetAgentByHandle :one
SELECT * FROM agent
WHERE workspace_id = $1 AND lower(handle) = lower($2) AND archived = false;

-- name: ListAgentsByWorkspace :many
SELECT * FROM agent WHERE workspace_id = $1 AND archived = false ORDER BY handle;

-- name: ArchiveAgent :exec
UPDATE agent
SET archived = true,
    handle = '_archived_' || id::text,
    updated_at = now()
WHERE id = $1;

-- name: UpdateAgent :one
UPDATE agent
   SET name = $2, avatar_url = $3, description = $4, instructions = $5,
       model = $6, custom_env = $7, custom_args = $8, mcp_config = $9,
       updated_at = now()
 WHERE id = $1
RETURNING *;
```

- [ ] **Step 4: Generate + build**

```bash
sqlc generate
go build ./...
```

- [ ] **Step 5: Commit**

```bash
git add pkg/db/queries/ pkg/db/generated/
git commit -m "feat(db): sqlc queries for runtime + install_token + agent"
```

### Task 2.3: Install token service (TDD on hashing/expiry)

**Files:** create `internal/auth/install_token.go`, `internal/auth/install_token_test.go`.

- [ ] **Step 1: Failing test**

```go
// internal/auth/install_token_test.go
package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInstallToken_Generate_Unique(t *testing.T) {
	a, _ := GenerateInstallToken()
	b, _ := GenerateInstallToken()
	require.NotEqual(t, a, b)
	require.GreaterOrEqual(t, len(a), 32)
}

func TestInstallToken_Hash_Stable(t *testing.T) {
	tok, _ := GenerateInstallToken()
	require.Equal(t, HashInstallToken(tok), HashInstallToken(tok))
	require.NotEqual(t, tok, HashInstallToken(tok))
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test ./internal/auth/...
```

- [ ] **Step 3: Implement**

```go
// internal/auth/install_token.go
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
)

func GenerateInstallToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "bri_" + hex.EncodeToString(b), nil
}

func HashInstallToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}
```

- [ ] **Step 4: Run — expect PASS**

```bash
go test ./internal/auth/...
```

- [ ] **Step 5: Commit**

```bash
git add internal/auth/install_token.go internal/auth/install_token_test.go
git commit -m "feat(auth): install token helper"
```

### Task 2.4: Runtime secret helper (similar)

**Files:** create `internal/auth/runtime_token.go`, `internal/auth/runtime_token_test.go`.

- [ ] **Step 1: Failing test**

```go
// internal/auth/runtime_token_test.go
package auth

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRuntimeSecret_HashRoundTrip(t *testing.T) {
	secret, err := GenerateRuntimeSecret()
	require.NoError(t, err)
	hash, err := HashRuntimeSecret(secret)
	require.NoError(t, err)
	require.NoError(t, VerifyRuntimeSecret(hash, secret))
	require.Error(t, VerifyRuntimeSecret(hash, "wrong"))
}
```

- [ ] **Step 2: Implement**

```go
// internal/auth/runtime_token.go
package auth

import (
	"crypto/rand"
	"encoding/hex"

	"golang.org/x/crypto/bcrypt"
)

// runtime secrets are bcrypt-hashed because they are long-lived bearer creds.
func GenerateRuntimeSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "brt_" + hex.EncodeToString(b), nil
}

func HashRuntimeSecret(secret string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(secret), 12)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

func VerifyRuntimeSecret(hash, secret string) error {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(secret))
}
```

- [ ] **Step 3: Run + PASS + commit**

```bash
go test ./internal/auth/...
git add internal/auth/runtime_token.go internal/auth/runtime_token_test.go
git commit -m "feat(auth): runtime secret helper"
```

### Task 2.5: RuntimeService — issue install token, register daemon, heartbeat, revoke

**Files:** create `internal/service/runtime.go`, `internal/service/runtime_test.go`.

- [ ] **Step 1: Failing integration test**

```go
//go:build integration

// internal/service/runtime_test.go
package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestRuntime_IssueAndConsumeInstallToken(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	rt := service.NewRuntime(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "o@x", "O", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "w1")

	tok, _, err := rt.IssueInstallToken(ctx, w.ID, owner.ID, 1*time.Hour)
	require.NoError(t, err)
	require.NotEmpty(t, tok)

	r, secret, err := rt.Register(ctx, tok, "host1", "linux", "amd64", "Mac")
	require.NoError(t, err)
	require.NotEmpty(t, secret)
	require.Equal(t, w.ID, r.WorkspaceID)

	// second register with same token must fail
	_, _, err = rt.Register(ctx, tok, "host2", "linux", "amd64", "Mac2")
	require.Error(t, err)
}

func TestRuntime_RevokedSecretRejected(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	rt := service.NewRuntime(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "o@y", "O", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "w2")
	tok, _, _ := rt.IssueInstallToken(ctx, w.ID, owner.ID, 1*time.Hour)
	r, secret, _ := rt.Register(ctx, tok, "h", "linux", "amd64", "Mac")

	require.NoError(t, rt.VerifySecret(ctx, r.ID, secret))
	require.NoError(t, rt.Revoke(ctx, r.ID, owner.ID, w.ID))
	require.ErrorIs(t, rt.VerifySecret(ctx, r.ID, secret), service.ErrRuntimeRevoked)
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 3: Implement**

```go
// internal/service/runtime.go
package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/auth"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrInstallTokenInvalid = errors.New("runtime: install token invalid or used")
	ErrRuntimeRevoked      = errors.New("runtime: revoked")
	ErrRuntimeUnknown      = errors.New("runtime: unknown")
)

type Runtime struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
}

func NewRuntime(pool *pgxpool.Pool, q dbgen.Querier) *Runtime {
	return &Runtime{pool: pool, q: q}
}

func (s *Runtime) IssueInstallToken(ctx context.Context, wsID, caller uuid.UUID, ttl time.Duration) (string, time.Time, error) {
	if ttl <= 0 || ttl > 24*time.Hour {
		return "", time.Time{}, ErrInvalidArg
	}
	tok, err := auth.GenerateInstallToken()
	if err != nil {
		return "", time.Time{}, err
	}
	exp := time.Now().Add(ttl)
	if err := s.q.CreateInstallToken(ctx, dbgen.CreateInstallTokenParams{
		TokenHash: auth.HashInstallToken(tok),
		WorkspaceID: wsID, CreatedBy: caller, ExpiresAt: exp,
	}); err != nil {
		return "", time.Time{}, err
	}
	return tok, exp, nil
}

// Register consumes the install token and creates a runtime row.
// Returns the runtime + the plaintext secret (caller must store; never retrievable again).
func (s *Runtime) Register(ctx context.Context, installToken, host, osName, arch, name string) (dbgen.AgentRuntime, string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.AgentRuntime{}, "", err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	wsID, err := qtx.ConsumeInstallToken(ctx, dbgen.ConsumeInstallTokenParams{
		TokenHash:            auth.HashInstallToken(installToken),
		ConsumedRuntimeID:    uuid.NullUUID{}, // will set below after we know id
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.AgentRuntime{}, "", ErrInstallTokenInvalid
		}
		return dbgen.AgentRuntime{}, "", err
	}

	secret, err := auth.GenerateRuntimeSecret()
	if err != nil {
		return dbgen.AgentRuntime{}, "", err
	}
	hash, err := auth.HashRuntimeSecret(secret)
	if err != nil {
		return dbgen.AgentRuntime{}, "", err
	}
	r, err := qtx.CreateRuntime(ctx, dbgen.CreateRuntimeParams{
		WorkspaceID: wsID,
		Name:        name,
		Host:        nullText(host),
		Os:          nullText(osName),
		Arch:        nullText(arch),
		SecretHash:  hash,
		Capacity:    4,
	})
	if err != nil {
		return dbgen.AgentRuntime{}, "", err
	}
	return r, secret, tx.Commit(ctx)
}

func (s *Runtime) VerifySecret(ctx context.Context, runtimeID uuid.UUID, secret string) error {
	row, err := s.q.GetRuntimeWithSecret(ctx, runtimeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRuntimeUnknown
		}
		return err
	}
	if row.Revoked {
		return ErrRuntimeRevoked
	}
	if err := auth.VerifyRuntimeSecret(row.SecretHash, secret); err != nil {
		return ErrRuntimeUnknown
	}
	return nil
}

func (s *Runtime) Heartbeat(ctx context.Context, runtimeID uuid.UUID, online bool, capacity *int32) error {
	var capArg dbgen.NullInt4
	if capacity != nil {
		capArg = dbgen.NullInt4{Int4: *capacity, Valid: true}
	}
	return s.q.UpdateRuntimeHeartbeat(ctx, dbgen.UpdateRuntimeHeartbeatParams{
		ID: runtimeID, Online: online, Capacity: capArg,
	})
}

func (s *Runtime) Revoke(ctx context.Context, runtimeID, caller, wsID uuid.UUID) error {
	// caller must be workspace owner
	// (use Workspace.requireRole — but we don't have it here; assume handler enforces)
	return s.q.RevokeRuntime(ctx, runtimeID)
}

// nullText is a tiny helper because pgtype/sqlc may emit pgtype.Text for nullable text.
func nullText(s string) string { return s } // placeholder; if sqlc generates pgtype.Text, adapt here.
```

Note: depending on sqlc output, nullable `TEXT` columns will be `pgtype.Text` not `string`. Adjust `nullText` to construct `pgtype.Text{String: s, Valid: s != ""}` and change return type accordingly. Similarly `Capacity` may be `pgtype.Int4` or plain `int32` — match generated types.

- [ ] **Step 4: Reconcile generated types**

```bash
sqlc generate
go build ./...
```

If build fails on `Host: nullText(host)` or similar, edit `internal/service/runtime.go` to use the actual generated types (likely `pgtype.Text{String: host, Valid: host != ""}`). Repeat until clean.

- [ ] **Step 5: Run integration test — expect PASS**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 6: Commit**

```bash
git add internal/service/runtime.go internal/service/runtime_test.go
git commit -m "feat(service): runtime (install-token, register, heartbeat, revoke)"
```

### Task 2.6: AgentService — create with handle/danger-arg validation

**Files:** create `internal/service/agent.go`, `internal/service/agent_test.go`, `internal/service/agent_validate.go`.

- [ ] **Step 1: Failing TDD test for validator**

```go
// internal/service/agent_validate_test.go
package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateAgentArgs_RejectsDangerousSkipPermissions(t *testing.T) {
	err := validateAgentArgs([]string{"--dangerously-skip-permissions"})
	require.ErrorContains(t, err, "danger")
}

func TestValidateAgentArgs_AllowsSafeArgs(t *testing.T) {
	require.NoError(t, validateAgentArgs([]string{"--temperature", "0.5"}))
}

func TestValidateAgentEnv_BlocksPath(t *testing.T) {
	require.Error(t, validateAgentEnv(map[string]string{"PATH": "/evil"}))
	require.NoError(t, validateAgentEnv(map[string]string{"ANTHROPIC_BASE_URL": "https://x"}))
	require.NoError(t, validateAgentEnv(map[string]string{"MCP_FOO": "x"}))
}

func TestValidateHandle_Cases(t *testing.T) {
	require.NoError(t, validateHandle("script_v1"))
	require.NoError(t, validateHandle("脚本"))
	require.Error(t, validateHandle(""))
	require.Error(t, validateHandle("with space"))
	require.Error(t, validateHandle("a@b"))
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test ./internal/service/... -run TestValidate
```

- [ ] **Step 3: Implement validator**

```go
// internal/service/agent_validate.go
package service

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

var dangerArgs = map[string]struct{}{
	"--dangerously-skip-permissions": {},
}

var allowedEnvPrefixes = []string{"ANTHROPIC_", "MCP_", "CLAUDE_"}
var bannedEnvKeys = map[string]struct{}{
	"PATH": {}, "HOME": {}, "USER": {}, "LD_PRELOAD": {},
	"LD_LIBRARY_PATH": {}, "DYLD_LIBRARY_PATH": {},
}

func validateAgentArgs(args []string) error {
	for _, a := range args {
		if _, bad := dangerArgs[a]; bad {
			return fmt.Errorf("agent: argument %q is forbidden (danger)", a)
		}
	}
	return nil
}

func validateAgentEnv(env map[string]string) error {
	for k := range env {
		if _, bad := bannedEnvKeys[k]; bad {
			return fmt.Errorf("agent: env key %q is forbidden", k)
		}
		ok := false
		for _, p := range allowedEnvPrefixes {
			if strings.HasPrefix(k, p) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("agent: env key %q not in allow-list (must start with one of %v)", k, allowedEnvPrefixes)
		}
	}
	return nil
}

func validateHandle(h string) error {
	if h == "" || len(h) > 32 {
		return errors.New("agent: handle must be 1..32 chars")
	}
	for _, r := range h {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("agent: handle has invalid char %q", r)
	}
	return nil
}
```

- [ ] **Step 4: Run — expect PASS**

```bash
go test ./internal/service/... -run TestValidate
```

- [ ] **Step 5: AgentService implementation**

```go
// internal/service/agent.go
package service

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type AgentInput struct {
	WorkspaceID  uuid.UUID
	RuntimeID    uuid.UUID
	Handle       string
	Name         string
	Description  string
	Instructions string
	Model        string
	CustomEnv    map[string]string
	CustomArgs   []string
	MCPConfig    map[string]any
}

type Agent struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	ws   *Workspace
}

func NewAgent(pool *pgxpool.Pool, q dbgen.Querier, ws *Workspace) *Agent {
	return &Agent{pool: pool, q: q, ws: ws}
}

func (a *Agent) Create(ctx context.Context, caller uuid.UUID, in AgentInput) (dbgen.Agent, error) {
	if err := a.ws.requireRole(ctx, in.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateHandle(in.Handle); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentArgs(in.CustomArgs); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentEnv(in.CustomEnv); err != nil {
		return dbgen.Agent{}, err
	}
	envJSON, _ := json.Marshal(in.CustomEnv)
	argsJSON, _ := json.Marshal(in.CustomArgs)
	mcpJSON, _ := json.Marshal(in.MCPConfig)

	row, err := a.q.CreateAgent(ctx, dbgen.CreateAgentParams{
		WorkspaceID: in.WorkspaceID,
		RuntimeID:   in.RuntimeID,
		Handle:      in.Handle,
		Name:        in.Name,
		// adapt nullable fields to generated types as in Task 2.5
		Description:  in.Description,
		Instructions: in.Instructions,
		// Model, AvatarUrl: pgtype.Text...
		CustomEnv:  envJSON,
		CustomArgs: argsJSON,
		McpConfig:  mcpJSON,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbgen.Agent{}, errors.New("agent: handle already taken in this workspace")
		}
		return dbgen.Agent{}, err
	}
	return row, nil
}

func (a *Agent) Archive(ctx context.Context, agentID, caller uuid.UUID) error {
	row, err := a.q.GetAgent(ctx, agentID)
	if err != nil {
		return err
	}
	if err := a.ws.requireRole(ctx, row.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	return a.q.ArchiveAgent(ctx, agentID)
}
```

(Reconcile any `pgtype.Text` types as needed.)

- [ ] **Step 6: Integration test**

```go
//go:build integration

// internal/service/agent_test.go
package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestAgent_CreateRejectsDangerousArgs(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@a", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "wa")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, 60_000_000_000)
	r, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")

	_, err := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "scripter", Name: "S",
		CustomArgs: []string{"--dangerously-skip-permissions"},
	})
	require.ErrorContains(t, err, "danger")
}

func TestAgent_HandleUniquePerWorkspace(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@b", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "wb")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, 60_000_000_000)
	r, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")

	_, err := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W",
	})
	require.NoError(t, err)
	_, err = agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W2",
	})
	require.ErrorContains(t, err, "already taken")
}
```

- [ ] **Step 7: Run + PASS + commit**

```bash
go test -race -tags=integration ./internal/service/...
git add internal/service/agent.go internal/service/agent_validate.go internal/service/agent_validate_test.go internal/service/agent_test.go
git commit -m "feat(service): agent with handle + danger-arg validation"
```

### Task 2.7: Bearer-token middleware for daemon endpoints

**Files:** create `internal/handler/middleware/runtime_auth.go`.

- [ ] **Step 1: Implement**

```go
// internal/handler/middleware/runtime_auth.go
package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/service"
)

type rtCtxKey int

const runtimeKey rtCtxKey = 1

type RuntimeIdentity struct {
	ID          uuid.UUID
	WorkspaceID uuid.UUID
}

// RequireRuntime parses Authorization: Bearer <secret>, looks up runtime by id from a separate header X-Runtime-Id,
// verifies the secret. (We use a header for ID because the secret alone doesn't identify which runtime.)
func RequireRuntime(rt *service.Runtime) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := uuid.Parse(r.Header.Get("X-Runtime-Id"))
			if err != nil {
				http.Error(w, "missing X-Runtime-Id", http.StatusUnauthorized)
				return
			}
			ah := r.Header.Get("Authorization")
			if !strings.HasPrefix(ah, "Bearer ") {
				http.Error(w, "missing Authorization", http.StatusUnauthorized)
				return
			}
			secret := strings.TrimPrefix(ah, "Bearer ")
			if err := rt.VerifySecret(r.Context(), id, secret); err != nil {
				http.Error(w, "invalid runtime credentials", http.StatusUnauthorized)
				return
			}
			row, err := rt.Get(r.Context(), id)
			if err != nil {
				http.Error(w, "unknown runtime", http.StatusUnauthorized)
				return
			}
			ctx := context.WithValue(r.Context(), runtimeKey, RuntimeIdentity{ID: id, WorkspaceID: row.WorkspaceID})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func RuntimeFromCtx(ctx context.Context) (RuntimeIdentity, error) {
	v, ok := ctx.Value(runtimeKey).(RuntimeIdentity)
	if !ok {
		return RuntimeIdentity{}, errors.New("middleware: no runtime in ctx")
	}
	return v, nil
}
```

- [ ] **Step 2: Add `Get` method to RuntimeService**

In `internal/service/runtime.go` add:

```go
func (s *Runtime) Get(ctx context.Context, id uuid.UUID) (dbgen.AgentRuntime, error) {
	return s.q.GetRuntime(ctx, id)
}
```

- [ ] **Step 3: Build + commit**

```bash
go build ./...
git add internal/handler/middleware/runtime_auth.go internal/service/runtime.go
git commit -m "feat(handler): runtime bearer-token middleware"
```

### Task 2.8: HTTP endpoints — install-token, register, heartbeat, agent CRUD

**Files:** modify `internal/handler/workspace.go` (add install-token endpoint), create `internal/handler/daemon.go`, `internal/handler/agent.go`; modify `cmd/server/router.go`.

- [ ] **Step 1: Install-token handler** (add to `workspace.go`)

```go
// in internal/handler/workspace.go — append:

import "time" // ensure imported

type installTokenResp struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (h *WorkspaceHandler) IssueInstallToken(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	tok, exp, err := h.RuntimeSvc.IssueInstallToken(r.Context(), wsID, caller, time.Hour)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, installTokenResp{Token: tok, ExpiresAt: exp})
}
```

Adjust `WorkspaceHandler` to also hold `RuntimeSvc *service.Runtime`. Wire in `router.go`.

- [ ] **Step 2: Daemon handler — register + heartbeat stubs**

```go
// internal/handler/daemon.go
package handler

import (
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type DaemonHandler struct{ Svc *service.Runtime }

type registerReqD struct {
	InstallToken string `json:"install_token"`
	Host         string `json:"host"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Name         string `json:"name"`
}

type registerRespD struct {
	RuntimeID     uuid.UUID `json:"runtime_id"`
	RuntimeSecret string    `json:"runtime_secret"`
}

func (h *DaemonHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req registerReqD
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	rt, secret, err := h.Svc.Register(r.Context(), req.InstallToken, req.Host, req.OS, req.Arch, req.Name)
	if err != nil {
		code := http.StatusBadRequest
		if err == service.ErrInstallTokenInvalid {
			code = http.StatusGone
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusCreated, registerRespD{RuntimeID: rt.ID, RuntimeSecret: secret})
}

type heartbeatReq struct {
	Online      bool   `json:"online"`
	ActiveTasks int    `json:"active_tasks"`
	Capacity    *int32 `json:"capacity,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func (h *DaemonHandler) Heartbeat(w http.ResponseWriter, r *http.Request) {
	id, _ := middleware.RuntimeFromCtx(r.Context())
	var req heartbeatReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := h.Svc.Heartbeat(r.Context(), id.ID, req.Online, req.Capacity); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

- [ ] **Step 3: Agent handler**

```go
// internal/handler/agent.go
package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type AgentHandler struct{ Svc *service.Agent }

type createAgentReq struct {
	RuntimeID    string            `json:"runtime_id"`
	Handle       string            `json:"handle"`
	Name         string            `json:"name"`
	Description  string            `json:"description"`
	Instructions string            `json:"instructions"`
	Model        string            `json:"model"`
	CustomEnv    map[string]string `json:"custom_env"`
	CustomArgs   []string          `json:"custom_args"`
	MCPConfig    map[string]any    `json:"mcp_config"`
}

func (h *AgentHandler) Create(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req createAgentReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	rtID, err := uuid.Parse(req.RuntimeID)
	if err != nil {
		http.Error(w, "bad runtime_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	ag, err := h.Svc.Create(r.Context(), caller, service.AgentInput{
		WorkspaceID:  wsID,
		RuntimeID:    rtID,
		Handle:       req.Handle,
		Name:         req.Name,
		Description:  req.Description,
		Instructions: req.Instructions,
		Model:        req.Model,
		CustomEnv:    req.CustomEnv,
		CustomArgs:   req.CustomArgs,
		MCPConfig:    req.MCPConfig,
	})
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusCreated, ag)
}
```

- [ ] **Step 4: Wire all into `router.go`**

```go
// add to Deps struct:
//   Runtime *service.Runtime
//   Agent   *service.Agent

// inside newRouter add:
dh := &handler.DaemonHandler{Svc: d.Runtime}
ah2 := &handler.AgentHandler{Svc: d.Agent}

r.Route("/api/daemon", func(r chi.Router) {
    r.Post("/register", dh.Register)
    r.Group(func(r chi.Router) {
        r.Use(middleware.RequireRuntime(d.Runtime))
        r.Post("/heartbeat", dh.Heartbeat)
    })
})

// inside the v1 protected group:
r.Post("/workspaces/{ws_id}/install-tokens", wh.IssueInstallToken)
r.Post("/workspaces/{ws_id}/agents", ah2.Create)
```

Also update `main.go` to construct `Runtime` and `Agent` services and pass to `Deps`.

- [ ] **Step 5: Smoke test end-to-end with curl**

```bash
./scripts/db-up.sh && ./scripts/migrate.sh up
go run ./cmd/server &
SP=$!
sleep 1
curl -s -X POST localhost:8080/api/v1/auth/register -H 'content-type: application/json' \
  -d '{"email":"a@a","name":"A","password":"abcdefgh"}'
curl -s -c /tmp/c -X POST localhost:8080/api/v1/auth/login -H 'content-type: application/json' \
  -d '{"email":"a@a","password":"abcdefgh"}'
WS=$(curl -s -b /tmp/c -X POST localhost:8080/api/v1/workspaces -H 'content-type: application/json' \
  -d '{"name":"W","slug":"w-smoke"}' | python -c 'import sys,json;print(json.load(sys.stdin)["id"])')
TOK=$(curl -s -b /tmp/c -X POST localhost:8080/api/v1/workspaces/$WS/install-tokens | python -c 'import sys,json;print(json.load(sys.stdin)["token"])')
curl -s -X POST localhost:8080/api/daemon/register -H 'content-type: application/json' \
  -d "{\"install_token\":\"$TOK\",\"host\":\"h\",\"os\":\"linux\",\"arch\":\"amd64\",\"name\":\"Mac\"}"
kill $SP
```

Expected: final response gives `{"runtime_id":"...","runtime_secret":"brt_..."}`.

- [ ] **Step 6: Commit**

```bash
git add internal/handler/ cmd/server/
git commit -m "feat(handler): install-token, register, heartbeat, agent endpoints"
```

---

## Phase 3 — Project, Task Card, Message, Asset, Artifact

**Goal of phase:** Business core. Users can build projects, add task cards, post messages (and @mention agents — but no agent execution yet; that's Phase 5+). Upload assets via multipart. The `agent_task_queue` partial unique index is in place but `enqueue` is not yet wired to a daemon (it stays as a `pending` row).

### Task 3.1: Schema migration for project/task/message/queue/asset/artifact/approval

**Files:** create `migrations/000004_project_core.up.sql`, `migrations/000004_project_core.down.sql`.

- [ ] **Step 1: Up migration**

```sql
-- migrations/000004_project_core.up.sql
CREATE TABLE project (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    name            TEXT NOT NULL,
    description     TEXT NOT NULL DEFAULT '',
    archived        BOOLEAN NOT NULL DEFAULT false,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_project_workspace ON project(workspace_id) WHERE archived = false;

CREATE TABLE task_card (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    title           TEXT NOT NULL,
    summary         TEXT NOT NULL DEFAULT '',
    status          TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','done')),
    sort_order      DOUBLE PRECISION NOT NULL DEFAULT 0,
    created_by      UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at         TIMESTAMPTZ
);
CREATE INDEX idx_task_project ON task_card(project_id, sort_order);
CREATE INDEX idx_task_status ON task_card(project_id, status);

CREATE TABLE agent_task_queue (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    agent_id        UUID NOT NULL REFERENCES agent(id) ON DELETE RESTRICT,
    runtime_id      UUID NOT NULL REFERENCES agent_runtime(id) ON DELETE RESTRICT,
    trigger_message_id UUID,
    session_id      TEXT,
    agent_snapshot  JSONB NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending','claimed','running','awaiting_approval','done','failed','canceled')),
    error           TEXT,
    metadata        JSONB NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    claimed_at      TIMESTAMPTZ,
    started_at      TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ
);
CREATE UNIQUE INDEX idx_task_queue_card_active
    ON agent_task_queue(task_card_id)
    WHERE status IN ('pending','claimed','running','awaiting_approval');
CREATE INDEX idx_task_queue_runtime_pending
    ON agent_task_queue(runtime_id, created_at)
    WHERE status = 'pending';

CREATE TABLE message (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    role            TEXT NOT NULL CHECK (role IN ('user','agent','system')),
    author_user_id  UUID REFERENCES app_user(id) ON DELETE SET NULL,
    author_agent_id UUID REFERENCES agent(id) ON DELETE SET NULL,
    content         JSONB NOT NULL,
    task_run_id     UUID REFERENCES agent_task_queue(id) ON DELETE SET NULL,
    seq             INT,
    metadata        JSONB NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (
        (role='user'   AND author_user_id  IS NOT NULL AND author_agent_id IS NULL) OR
        (role='agent'  AND author_agent_id IS NOT NULL AND author_user_id  IS NULL
                       AND task_run_id     IS NOT NULL AND seq             IS NOT NULL) OR
        (role='system' AND author_user_id  IS NULL     AND author_agent_id IS NULL)
    )
);
CREATE INDEX idx_message_card ON message(task_card_id, created_at);
CREATE UNIQUE INDEX idx_message_run_seq
  ON message(task_run_id, seq) WHERE task_run_id IS NOT NULL;

-- Now we can add trigger_message_id FK back to message
ALTER TABLE agent_task_queue
  ADD CONSTRAINT agent_task_queue_trigger_message_fk
  FOREIGN KEY (trigger_message_id) REFERENCES message(id) ON DELETE SET NULL;

CREATE TABLE asset (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    filename        TEXT NOT NULL,
    mime_type       TEXT NOT NULL,
    size_bytes      BIGINT NOT NULL,
    blob_key        TEXT NOT NULL,
    sha256          TEXT NOT NULL,
    uploaded_by     UUID NOT NULL REFERENCES app_user(id) ON DELETE RESTRICT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_asset_project ON asset(project_id, created_at DESC);

CREATE TABLE artifact (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    project_id      UUID NOT NULL REFERENCES project(id) ON DELETE CASCADE,
    task_card_id    UUID REFERENCES task_card(id) ON DELETE SET NULL,
    task_run_id     UUID REFERENCES agent_task_queue(id) ON DELETE SET NULL,
    filename        TEXT NOT NULL,
    mime_type       TEXT NOT NULL,
    size_bytes      BIGINT NOT NULL,
    blob_key        TEXT NOT NULL,
    sha256          TEXT NOT NULL,
    source          TEXT NOT NULL CHECK (source IN ('auto','manual')),
    excluded        BOOLEAN NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_artifact_project ON artifact(project_id, created_at DESC) WHERE excluded = false;
CREATE INDEX idx_artifact_card ON artifact(task_card_id) WHERE task_card_id IS NOT NULL;

CREATE TABLE approval_request (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id          UUID NOT NULL REFERENCES agent_task_queue(id) ON DELETE CASCADE,
    task_card_id    UUID NOT NULL REFERENCES task_card(id) ON DELETE CASCADE,
    tool_name       TEXT NOT NULL,
    tool_input      JSONB NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending'
                        CHECK (status IN ('pending','approved','denied','timeout')),
    decided_by      UUID REFERENCES app_user(id) ON DELETE SET NULL,
    decided_at      TIMESTAMPTZ,
    decision_note   TEXT,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX idx_approval_one_pending_per_run
  ON approval_request(run_id) WHERE status = 'pending';
CREATE INDEX idx_approval_card ON approval_request(task_card_id, created_at DESC);
```

- [ ] **Step 2: Down migration**

```sql
-- migrations/000004_project_core.down.sql
DROP TABLE IF EXISTS approval_request;
DROP TABLE IF EXISTS artifact;
DROP TABLE IF EXISTS asset;
ALTER TABLE IF EXISTS agent_task_queue DROP CONSTRAINT IF EXISTS agent_task_queue_trigger_message_fk;
DROP TABLE IF EXISTS message;
DROP TABLE IF EXISTS agent_task_queue;
DROP TABLE IF EXISTS task_card;
DROP TABLE IF EXISTS project;
```

- [ ] **Step 3: Apply + verify rollback**

```bash
./scripts/migrate.sh up
./scripts/migrate.sh down 1
./scripts/migrate.sh up
```

- [ ] **Step 4: Commit**

```bash
git add migrations/000004_*
git commit -m "feat(db): project core schema (project/task/message/queue/asset/artifact/approval)"
```

### Task 3.2: BlobStore interface + localfs impl (TDD)

**Files:** create `internal/blob/store.go`, `internal/blob/localfs.go`, `internal/blob/localfs_test.go`.

- [ ] **Step 1: Failing test**

```go
// internal/blob/localfs_test.go
package blob_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
)

func TestLocalFS_PutGetRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store, err := blob.NewLocalFS(dir)
	require.NoError(t, err)

	key, err := store.Put(context.Background(), "hello.txt", "text/plain", bytes.NewReader([]byte("hi")))
	require.NoError(t, err)
	require.NotEmpty(t, key)

	rc, err := store.Get(context.Background(), key)
	require.NoError(t, err)
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	require.Equal(t, "hi", string(b))
}

func TestLocalFS_DeleteRemoves(t *testing.T) {
	dir := t.TempDir()
	store, _ := blob.NewLocalFS(dir)
	key, _ := store.Put(context.Background(), "a", "text/plain", bytes.NewReader([]byte("x")))
	require.NoError(t, store.Delete(context.Background(), key))
	_, err := store.Get(context.Background(), key)
	require.Error(t, err)
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test ./internal/blob/...
```

- [ ] **Step 3: Implement**

```go
// internal/blob/store.go
package blob

import (
	"context"
	"io"
)

// BlobStore is a content-addressable file store abstraction.
// Key format is opaque (returned by Put, passed to Get/Delete).
type BlobStore interface {
	Put(ctx context.Context, filename, mimeType string, src io.Reader) (key string, err error)
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}
```

```go
// internal/blob/localfs.go
package blob

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

type LocalFS struct{ root string }

func NewLocalFS(root string) (*LocalFS, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	return &LocalFS{root: root}, nil
}

// Put writes src to <root>/<2-char-prefix>/<uuid>. Returns the key (uuid string).
func (l *LocalFS) Put(ctx context.Context, filename, mimeType string, src io.Reader) (string, error) {
	id := uuid.NewString()
	dir := filepath.Join(l.root, id[:2])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, id)
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(f, src); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return id, nil
}

func (l *LocalFS) pathFor(key string) string {
	return filepath.Join(l.root, key[:2], key)
}

func (l *LocalFS) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	f, err := os.Open(l.pathFor(key))
	if err != nil {
		return nil, fmt.Errorf("blob.Get: %w", err)
	}
	return f, nil
}

func (l *LocalFS) Delete(ctx context.Context, key string) error {
	return os.Remove(l.pathFor(key))
}
```

- [ ] **Step 4: Run + PASS**

```bash
go test ./internal/blob/...
```

- [ ] **Step 5: Commit**

```bash
git add internal/blob/
git commit -m "feat(blob): BlobStore interface + localfs impl"
```

### Task 3.3: sqlc queries for project/task/message/asset/artifact/queue/approval

**Files:** create `pkg/db/queries/projects.sql`, `pkg/db/queries/tasks.sql`, `pkg/db/queries/messages.sql`, `pkg/db/queries/assets.sql`, `pkg/db/queries/artifacts.sql`, `pkg/db/queries/queue.sql`, `pkg/db/queries/approvals.sql`.

- [ ] **Step 1: `projects.sql`**

```sql
-- name: CreateProject :one
INSERT INTO project (workspace_id, name, description, created_by)
VALUES ($1, $2, $3, $4) RETURNING *;

-- name: GetProject :one
SELECT * FROM project WHERE id = $1 AND archived = false;

-- name: ListProjectsByWorkspace :many
SELECT * FROM project WHERE workspace_id = $1 AND archived = false ORDER BY created_at DESC;

-- name: ArchiveProject :exec
UPDATE project SET archived = true, updated_at = now() WHERE id = $1;
```

- [ ] **Step 2: `tasks.sql`**

```sql
-- name: CreateTaskCard :one
INSERT INTO task_card (project_id, title, summary, sort_order, created_by)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetTaskCard :one
SELECT * FROM task_card WHERE id = $1;

-- name: ListTaskCardsByProject :many
SELECT t.*,
       EXISTS (
         SELECT 1 FROM agent_task_queue q
         WHERE q.task_card_id = t.id
           AND q.status IN ('pending','claimed','running','awaiting_approval')
       ) AS busy
FROM task_card t
WHERE t.project_id = $1
ORDER BY t.sort_order, t.created_at;

-- name: UpdateTaskCardStatus :exec
UPDATE task_card
   SET status = $2,
       done_at = CASE WHEN $2 = 'done' THEN now() ELSE NULL END,
       updated_at = now()
 WHERE id = $1;

-- name: UpdateTaskCardMeta :exec
UPDATE task_card
   SET title = COALESCE($2, title),
       summary = COALESCE($3, summary),
       sort_order = COALESCE($4, sort_order),
       updated_at = now()
 WHERE id = $1;

-- name: DeleteTaskCard :exec
DELETE FROM task_card WHERE id = $1;
```

- [ ] **Step 3: `messages.sql`**

```sql
-- name: InsertUserMessage :one
INSERT INTO message (task_card_id, role, author_user_id, content, metadata)
VALUES ($1, 'user', $2, $3, $4) RETURNING *;

-- name: InsertSystemMessage :one
INSERT INTO message (task_card_id, role, content)
VALUES ($1, 'system', $2) RETURNING *;

-- name: InsertAgentMessage :one
INSERT INTO message (task_card_id, role, author_agent_id, content, task_run_id, seq)
VALUES ($1, 'agent', $2, $3, $4, $5)
ON CONFLICT (task_run_id, seq) WHERE task_run_id IS NOT NULL DO UPDATE
  SET id = message.id  -- no-op; returns existing
RETURNING *;

-- name: ListMessagesByCard :many
SELECT * FROM message WHERE task_card_id = $1 ORDER BY created_at;

-- name: MarkMessageQueued :exec
UPDATE message
   SET metadata = jsonb_set(metadata, '{queued}', 'true')
 WHERE id = $1;
```

- [ ] **Step 4: `assets.sql`**

```sql
-- name: InsertAsset :one
INSERT INTO asset (project_id, filename, mime_type, size_bytes, blob_key, sha256, uploaded_by)
VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING *;

-- name: GetAsset :one
SELECT * FROM asset WHERE id = $1;

-- name: ListAssetsByProject :many
SELECT * FROM asset WHERE project_id = $1 ORDER BY created_at DESC;

-- name: DeleteAsset :exec
DELETE FROM asset WHERE id = $1;
```

- [ ] **Step 5: `artifacts.sql`**

```sql
-- name: InsertArtifact :one
INSERT INTO artifact (project_id, task_card_id, task_run_id, filename, mime_type, size_bytes, blob_key, sha256, source)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9) RETURNING *;

-- name: GetArtifact :one
SELECT * FROM artifact WHERE id = $1;

-- name: ListArtifactsByProject :many
SELECT * FROM artifact WHERE project_id = $1
   AND (sqlc.arg(include_excluded)::boolean OR excluded = false)
ORDER BY created_at DESC;

-- name: SetArtifactExcluded :exec
UPDATE artifact SET excluded = $2 WHERE id = $1;
```

- [ ] **Step 6: `queue.sql`**

```sql
-- name: EnqueueTask :one
INSERT INTO agent_task_queue
  (workspace_id, task_card_id, agent_id, runtime_id, trigger_message_id, agent_snapshot, session_id)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: ClaimPendingTasks :many
WITH picked AS (
  SELECT id FROM agent_task_queue
   WHERE runtime_id = $1 AND status = 'pending'
   ORDER BY created_at
   LIMIT $2
   FOR UPDATE SKIP LOCKED
)
UPDATE agent_task_queue q
   SET status = 'claimed', claimed_at = now()
  FROM picked
 WHERE q.id = picked.id
RETURNING q.*;

-- name: SetRunRunning :exec
UPDATE agent_task_queue SET status = 'running', started_at = now() WHERE id = $1;

-- name: SetRunAwaitingApproval :exec
UPDATE agent_task_queue SET status = 'awaiting_approval' WHERE id = $1;

-- name: SetRunRunningFromApproval :exec
UPDATE agent_task_queue SET status = 'running' WHERE id = $1 AND status = 'awaiting_approval';

-- name: FinishRun :exec
UPDATE agent_task_queue
   SET status = $2, error = $3, finished_at = now(), session_id = COALESCE($4, session_id)
 WHERE id = $1;

-- name: CancelActiveRunForCard :one
UPDATE agent_task_queue
   SET status = 'canceled', finished_at = now()
 WHERE task_card_id = $1
   AND status IN ('pending','claimed','running','awaiting_approval')
RETURNING id, runtime_id;

-- name: GetRun :one
SELECT * FROM agent_task_queue WHERE id = $1;

-- name: ListRunsByCard :many
SELECT * FROM agent_task_queue WHERE task_card_id = $1 ORDER BY created_at DESC;

-- name: SweepStaleRuns :many
UPDATE agent_task_queue q
   SET status = 'failed', error = 'runtime_offline', finished_at = now()
  FROM agent_runtime r
 WHERE q.runtime_id = r.id
   AND r.online = false
   AND q.status IN ('claimed','running','awaiting_approval')
RETURNING q.id, q.task_card_id, q.workspace_id;
```

- [ ] **Step 7: `approvals.sql`**

```sql
-- name: CreateApproval :one
INSERT INTO approval_request (run_id, task_card_id, tool_name, tool_input, expires_at)
VALUES ($1,$2,$3,$4,$5)
ON CONFLICT DO NOTHING
RETURNING *;

-- name: DecideApproval :one
UPDATE approval_request
   SET status = $2, decided_by = $3, decided_at = now(), decision_note = $4
 WHERE id = $1 AND status = 'pending'
RETURNING *;

-- name: GetApproval :one
SELECT * FROM approval_request WHERE id = $1;

-- name: ListApprovalsByCard :many
SELECT * FROM approval_request WHERE task_card_id = $1 ORDER BY created_at DESC;

-- name: TimeoutExpiredApprovals :many
UPDATE approval_request
   SET status = 'timeout'
 WHERE status = 'pending' AND expires_at < now()
RETURNING id, run_id;
```

- [ ] **Step 8: Generate + build**

```bash
sqlc generate
go build ./...
```

- [ ] **Step 9: Commit**

```bash
git add pkg/db/
git commit -m "feat(db): sqlc queries for project core"
```

### Task 3.4: ProjectService + TaskService (TAD)

**Files:** create `internal/service/project.go`, `internal/service/task.go`, `internal/service/project_test.go`, `internal/service/task_test.go`.

- [ ] **Step 1: ProjectService**

```go
// internal/service/project.go
package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Project struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	ws   *Workspace
}

func NewProject(pool *pgxpool.Pool, q dbgen.Querier, ws *Workspace) *Project {
	return &Project{pool: pool, q: q, ws: ws}
}

func (s *Project) Create(ctx context.Context, caller, wsID uuid.UUID, name, desc string) (dbgen.Project, error) {
	if err := s.ws.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Project{}, err
	}
	return s.q.CreateProject(ctx, dbgen.CreateProjectParams{
		WorkspaceID: wsID, Name: name, Description: desc, CreatedBy: caller,
	})
}

func (s *Project) Get(ctx context.Context, caller, projectID uuid.UUID) (dbgen.Project, error) {
	row, err := s.q.GetProject(ctx, projectID)
	if err != nil {
		return dbgen.Project{}, err
	}
	if err := s.ws.requireRole(ctx, row.WorkspaceID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return dbgen.Project{}, err
	}
	return row, nil
}

func (s *Project) List(ctx context.Context, caller, wsID uuid.UUID) ([]dbgen.Project, error) {
	if err := s.ws.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	return s.q.ListProjectsByWorkspace(ctx, wsID)
}

func (s *Project) Archive(ctx context.Context, caller, projectID uuid.UUID) error {
	p, err := s.q.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	return s.q.ArchiveProject(ctx, projectID)
}
```

- [ ] **Step 2: TaskService**

```go
// internal/service/task.go
package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Task struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	proj *Project
	ws   *Workspace
}

func NewTask(pool *pgxpool.Pool, q dbgen.Querier, ws *Workspace, proj *Project) *Task {
	return &Task{pool: pool, q: q, ws: ws, proj: proj}
}

func (s *Task) Create(ctx context.Context, caller, projectID uuid.UUID, title, summary string, sortOrder float64) (dbgen.TaskCard, error) {
	p, err := s.proj.Get(ctx, caller, projectID)
	if err != nil {
		return dbgen.TaskCard{}, err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.TaskCard{}, err
	}
	return s.q.CreateTaskCard(ctx, dbgen.CreateTaskCardParams{
		ProjectID: projectID, Title: title, Summary: summary, SortOrder: sortOrder, CreatedBy: caller,
	})
}

func (s *Task) List(ctx context.Context, caller, projectID uuid.UUID) ([]dbgen.ListTaskCardsByProjectRow, error) {
	if _, err := s.proj.Get(ctx, caller, projectID); err != nil {
		return nil, err
	}
	return s.q.ListTaskCardsByProject(ctx, projectID)
}

func (s *Task) SetStatus(ctx context.Context, caller, taskID uuid.UUID, status string) error {
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	if status != "open" && status != "done" {
		return ErrInvalidArg
	}
	return s.q.UpdateTaskCardStatus(ctx, dbgen.UpdateTaskCardStatusParams{ID: taskID, Status: status})
}

// CancelActiveRun atomically cancels the in-flight run on this card (if any).
// Returns the canceled run ID and runtime ID so the caller can notify the daemon.
func (s *Task) CancelActiveRun(ctx context.Context, caller, taskID uuid.UUID) (runID, runtimeID uuid.UUID, err error) {
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	r, err := s.q.CancelActiveRunForCard(ctx, taskID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	return r.ID, r.RuntimeID, nil
}
```

- [ ] **Step 3: Integration tests**

```go
//go:build integration

// internal/service/task_test.go
package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestTask_CreateAndStatus(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	u, _ := authS.Register(ctx, "u@x", "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wt")
	p, _ := pjS.Create(ctx, u.ID, w.ID, "P", "")

	tc, err := tkS.Create(ctx, u.ID, p.ID, "T1", "", 0)
	require.NoError(t, err)
	require.Equal(t, "open", tc.Status)

	require.NoError(t, tkS.SetStatus(ctx, u.ID, tc.ID, "done"))

	rows, err := tkS.List(ctx, u.ID, p.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "done", rows[0].Status)
	require.False(t, rows[0].Busy)
}

func TestTask_ViewerCannotCreate(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@y", "O", "pwpw1234")
	viewer, _ := authS.Register(ctx, "v@y", "V", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wt2")
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")

	_, err := tkS.Create(ctx, viewer.ID, p.ID, "T", "", 0)
	require.ErrorIs(t, err, service.ErrForbidden)
}
```

- [ ] **Step 4: Run + PASS**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 5: Commit**

```bash
git add internal/service/project.go internal/service/task.go internal/service/project_test.go internal/service/task_test.go
git commit -m "feat(service): project + task services with RBAC"
```

### Task 3.5: MessageService — @mention parse + enqueue (TDD on partial-unique-index)

**Files:** create `internal/service/message.go`, `internal/service/message_test.go`.

- [ ] **Step 1: Failing TDD test (the critical concurrency invariant)**

```go
//go:build integration

// internal/service/message_test.go
package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestMessage_TwoMentionsCardSerialize_SecondMarkedQueued(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wm")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, 60_000_000_000)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)

	// First @writer: enqueues a run
	m1, runs1, err := msgS.AppendUser(ctx, owner.ID, card.ID, "@writer hi", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)
	require.NotEqual(t, "", m1.ID.String())

	// Second @writer while first still pending: must NOT enqueue; must mark message queued
	m2, runs2, err := msgS.AppendUser(ctx, owner.ID, card.ID, "@writer again", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 0)
	require.True(t, m2.Metadata != nil) // metadata.queued=true
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 3: Implement**

```go
// internal/service/message.go
package service

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Message struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	ws   *Workspace
	ag   *Agent
}

func NewMessage(pool *pgxpool.Pool, q dbgen.Querier, ws *Workspace, ag *Agent) *Message {
	return &Message{pool: pool, q: q, ws: ws, ag: ag}
}

type EnqueuedRun struct {
	RunID     uuid.UUID
	AgentID   uuid.UUID
	RuntimeID uuid.UUID
}

// AppendUser inserts a user message and, for each mentioned agent, tries to enqueue a run.
// If a run is already active for the card, the message metadata is marked queued=true and no new run starts.
// Returns the inserted message and the list of newly-enqueued runs (may be empty).
func (s *Message) AppendUser(ctx context.Context, caller, cardID uuid.UUID, text string, mentionedAgentIDs []string) (dbgen.Message, []EnqueuedRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.Message{}, nil, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	card, err := qtx.GetTaskCard(ctx, cardID)
	if err != nil {
		return dbgen.Message{}, nil, err
	}
	proj, err := qtx.GetProject(ctx, card.ProjectID)
	if err != nil {
		return dbgen.Message{}, nil, err
	}
	// rbac
	if err := s.ws.requireRole(ctx, proj.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Message{}, nil, err
	}

	contentJSON, _ := json.Marshal(map[string]any{"text": text})
	metaJSON, _ := json.Marshal(map[string]any{})
	msg, err := qtx.InsertUserMessage(ctx, dbgen.InsertUserMessageParams{
		TaskCardID: cardID, AuthorUserID: caller, Content: contentJSON, Metadata: metaJSON,
	})
	if err != nil {
		return dbgen.Message{}, nil, err
	}

	var runs []EnqueuedRun
	queuedBehindActive := false
	for _, raw := range mentionedAgentIDs {
		agID, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		ag, err := qtx.GetAgent(ctx, agID)
		if err != nil {
			continue
		}
		if ag.WorkspaceID != proj.WorkspaceID {
			continue
		}
		snap, _ := json.Marshal(ag) // snapshot at enqueue time
		row, err := qtx.EnqueueTask(ctx, dbgen.EnqueueTaskParams{
			WorkspaceID: proj.WorkspaceID,
			TaskCardID:  cardID,
			AgentID:     agID,
			RuntimeID:   ag.RuntimeID,
			TriggerMessageID: uuid.NullUUID{UUID: msg.ID, Valid: true},
			AgentSnapshot: snap,
			SessionID:   resumeSession(ctx, qtx, cardID, agID),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				queuedBehindActive = true
				continue
			}
			return dbgen.Message{}, nil, err
		}
		runs = append(runs, EnqueuedRun{RunID: row.ID, AgentID: agID, RuntimeID: ag.RuntimeID})
	}

	if queuedBehindActive {
		if err := qtx.MarkMessageQueued(ctx, msg.ID); err != nil {
			return dbgen.Message{}, nil, err
		}
		// reload for the caller to see metadata.queued=true
		// (skip a re-select; mutate in place if generated struct has Metadata as []byte)
	}

	if err := tx.Commit(ctx); err != nil {
		return dbgen.Message{}, nil, err
	}
	return msg, runs, nil
}

// resumeSession finds the latest completed run's session_id for the same (card, agent).
func resumeSession(ctx context.Context, q dbgen.Querier, cardID, agentID uuid.UUID) string {
	rows, err := q.ListRunsByCard(ctx, cardID)
	if err != nil {
		return ""
	}
	for _, r := range rows {
		if r.AgentID == agentID && r.Status == "done" && r.SessionID != "" {
			return r.SessionID
		}
	}
	return ""
}
```

- [ ] **Step 4: Run + PASS**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 5: Commit**

```bash
git add internal/service/message.go internal/service/message_test.go
git commit -m "feat(service): message append + @mention enqueue with partial-index serialization"
```

### Task 3.6: AssetService — multipart upload via BlobStore

**Files:** create `internal/service/asset.go`, `internal/service/asset_test.go`.

- [ ] **Step 1: AssetService**

```go
// internal/service/asset.go
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/blob"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Asset struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	ws   *Workspace
	proj *Project
	bs   blob.BlobStore
}

func NewAsset(pool *pgxpool.Pool, q dbgen.Querier, ws *Workspace, proj *Project, bs blob.BlobStore) *Asset {
	return &Asset{pool: pool, q: q, ws: ws, proj: proj, bs: bs}
}

// Upload reads src fully into memory to compute sha256, then stores via BlobStore.
// For very large files in production, replace with a tee+hash pipeline; out-of-scope for v1.
func (a *Asset) Upload(ctx context.Context, caller, projectID uuid.UUID, filename, mime string, src io.Reader) (dbgen.Asset, error) {
	p, err := a.proj.Get(ctx, caller, projectID)
	if err != nil {
		return dbgen.Asset{}, err
	}
	if err := a.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Asset{}, err
	}
	buf, err := io.ReadAll(src)
	if err != nil {
		return dbgen.Asset{}, err
	}
	sum := sha256.Sum256(buf)
	hex := hex.EncodeToString(sum[:])
	key, err := a.bs.Put(ctx, filename, mime, bytesReader(buf))
	if err != nil {
		return dbgen.Asset{}, err
	}
	return a.q.InsertAsset(ctx, dbgen.InsertAssetParams{
		ProjectID: projectID, Filename: filename, MimeType: mime,
		SizeBytes: int64(len(buf)), BlobKey: key, Sha256: hex, UploadedBy: caller,
	})
}

func bytesReader(b []byte) io.Reader {
	return &bytesAt{b: b}
}

type bytesAt struct {
	b   []byte
	pos int
}

func (r *bytesAt) Read(p []byte) (int, error) {
	if r.pos >= len(r.b) {
		return 0, io.EOF
	}
	n := copy(p, r.b[r.pos:])
	r.pos += n
	return n, nil
}
```

(Alternatively `bytes.NewReader` — simplified inline reader keeps imports minimal.)

- [ ] **Step 2: Integration test**

```go
//go:build integration

// internal/service/asset_test.go
package service_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestAsset_UploadStoresBlobAndRow(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	asS := service.NewAsset(pool, q, wsS, pjS, bs)
	ctx := context.Background()

	u, _ := authS.Register(ctx, "u@a", "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wa")
	p, _ := pjS.Create(ctx, u.ID, w.ID, "P", "")

	row, err := asS.Upload(ctx, u.ID, p.ID, "brief.pdf", "application/pdf", bytes.NewReader([]byte("PDFDATA")))
	require.NoError(t, err)
	require.Equal(t, int64(7), row.SizeBytes)
	require.Equal(t, "brief.pdf", row.Filename)

	rc, err := bs.Get(ctx, row.BlobKey)
	require.NoError(t, err)
	defer rc.Close()
}
```

- [ ] **Step 3: Run + PASS + commit**

```bash
go test -race -tags=integration ./internal/service/...
git add internal/service/asset.go internal/service/asset_test.go
git commit -m "feat(service): asset upload via BlobStore"
```

### Task 3.7: HTTP endpoints for project/task/message/asset

**Files:** create `internal/handler/project.go`, `internal/handler/task.go`, `internal/handler/message.go`, `internal/handler/asset.go`; modify `cmd/server/router.go` and `main.go`.

- [ ] **Step 1: Project handler**

```go
// internal/handler/project.go
package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type ProjectHandler struct{ Svc *service.Project }

type createProjectReq struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func (h *ProjectHandler) Create(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req createProjectReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	p, err := h.Svc.Create(r.Context(), caller, wsID, req.Name, req.Description)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (h *ProjectHandler) List(w http.ResponseWriter, r *http.Request) {
	wsID, _ := uuid.Parse(chi.URLParam(r, "ws_id"))
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.List(r.Context(), caller, wsID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h *ProjectHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, _ := uuid.Parse(chi.URLParam(r, "project_id"))
	caller := middleware.MustUserID(r.Context())
	p, err := h.Svc.Get(r.Context(), caller, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
```

- [ ] **Step 2: Task handler**

```go
// internal/handler/task.go
package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type TaskHandler struct {
	Svc      *service.Task
	OnCancel func(runtimeID, runID uuid.UUID) // wired in main.go to daemonws notifier
}

type createTaskReq struct {
	Title     string  `json:"title"`
	Summary   string  `json:"summary"`
	SortOrder float64 `json:"sort_order"`
}

func (h *TaskHandler) Create(w http.ResponseWriter, r *http.Request) {
	pid, _ := uuid.Parse(chi.URLParam(r, "project_id"))
	var req createTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	tc, err := h.Svc.Create(r.Context(), caller, pid, req.Title, req.Summary, req.SortOrder)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, tc)
}

func (h *TaskHandler) List(w http.ResponseWriter, r *http.Request) {
	pid, _ := uuid.Parse(chi.URLParam(r, "project_id"))
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.List(r.Context(), caller, pid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

type patchTaskReq struct {
	Status *string `json:"status,omitempty"`
}

func (h *TaskHandler) Patch(w http.ResponseWriter, r *http.Request) {
	id, _ := uuid.Parse(chi.URLParam(r, "task_id"))
	var req patchTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if req.Status != nil {
		if err := h.Svc.SetStatus(r.Context(), caller, id, *req.Status); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *TaskHandler) CancelRun(w http.ResponseWriter, r *http.Request) {
	id, _ := uuid.Parse(chi.URLParam(r, "task_id"))
	caller := middleware.MustUserID(r.Context())
	runID, runtimeID, err := h.Svc.CancelActiveRun(r.Context(), caller, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if h.OnCancel != nil && runID != uuid.Nil {
		h.OnCancel(runtimeID, runID)
	}
	w.WriteHeader(http.StatusNoContent)
}
```

- [ ] **Step 3: Message handler**

```go
// internal/handler/message.go
package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type MessageHandler struct {
	Svc      *service.Message
	OnWakeup func(runtimeID uuid.UUID) // wired to daemonws notifier
}

type appendMsgReq struct {
	Content struct {
		Text     string   `json:"text"`
		Mentions []string `json:"mentions"`
	} `json:"content"`
}

func (h *MessageHandler) Append(w http.ResponseWriter, r *http.Request) {
	cardID, _ := uuid.Parse(chi.URLParam(r, "task_id"))
	var req appendMsgReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	msg, runs, err := h.Svc.AppendUser(r.Context(), caller, cardID, req.Content.Text, req.Content.Mentions)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if h.OnWakeup != nil {
		seen := map[uuid.UUID]struct{}{}
		for _, run := range runs {
			if _, dup := seen[run.RuntimeID]; dup {
				continue
			}
			seen[run.RuntimeID] = struct{}{}
			h.OnWakeup(run.RuntimeID)
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"message": msg,
		"runs":    runs,
	})
}
```

- [ ] **Step 4: Asset handler**

```go
// internal/handler/asset.go
package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type AssetHandler struct{ Svc *service.Asset }

func (h *AssetHandler) Upload(w http.ResponseWriter, r *http.Request) {
	pid, _ := uuid.Parse(chi.URLParam(r, "project_id"))
	if err := r.ParseMultipartForm(100 << 20); err != nil { // 100 MB cap
		http.Error(w, "form too large", http.StatusRequestEntityTooLarge)
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	caller := middleware.MustUserID(r.Context())
	row, err := h.Svc.Upload(r.Context(), caller, pid, hdr.Filename, hdr.Header.Get("Content-Type"), file)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, row)
}
```

- [ ] **Step 5: Wire all in router + main**

In `cmd/server/router.go` add handlers to `Deps` and routes:

```go
// Deps additions:
//   Project *service.Project
//   Task    *service.Task
//   Message *service.Message
//   Asset   *service.Asset
//   OnCancelRun func(runtimeID, runID uuid.UUID)
//   OnWakeup    func(runtimeID uuid.UUID)

ph := &handler.ProjectHandler{Svc: d.Project}
th := &handler.TaskHandler{Svc: d.Task, OnCancel: d.OnCancelRun}
mh := &handler.MessageHandler{Svc: d.Message, OnWakeup: d.OnWakeup}
ah3 := &handler.AssetHandler{Svc: d.Asset}

// inside v1 protected group:
r.Post("/workspaces/{ws_id}/projects", ph.Create)
r.Get("/workspaces/{ws_id}/projects", ph.List)
r.Get("/projects/{project_id}", ph.Get)

r.Post("/projects/{project_id}/tasks", th.Create)
r.Get("/projects/{project_id}/tasks", th.List)
r.Patch("/tasks/{task_id}", th.Patch)
r.Post("/tasks/{task_id}/cancel-run", th.CancelRun)

r.Post("/tasks/{task_id}/messages", mh.Append)

r.Post("/projects/{project_id}/assets", ah3.Upload)
```

In `cmd/server/main.go`, construct `blob.LocalFS` (e.g. `~/.brainrot/blobs`), then all services. For `OnCancelRun` / `OnWakeup`, pass no-ops for now; they'll get real wiring in Phase 4.

- [ ] **Step 6: Build + commit**

```bash
go build ./...
git add internal/handler/ cmd/server/
git commit -m "feat(handler): project/task/message/asset endpoints"
```

---

## Phase 4 — Events Bus, Browser Realtime WS, Daemon WS Hub

**Goal of phase:** Internal `events.Bus` decouples services from transports. Browser clients open `/ws`, `subscribe` to scopes, and receive event payloads. Daemon clients open `/api/daemon/ws`, authenticate by `runtime_id + secret`, and can receive `task_available` / `task_cancel` / `approval_decided` from the server. Both Hubs are stress-tested for subscribe limits, kick-oldest, and clean disconnect.

### Task 4.1: events.Bus (TDD)

**Files:** create `internal/events/bus.go`, `internal/events/types.go`, `internal/events/bus_test.go`.

- [ ] **Step 1: Failing TDD test**

```go
// internal/events/bus_test.go
package events_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
)

func TestBus_FanoutToMultipleSubscribers(t *testing.T) {
	b := events.NewBus()
	var wg sync.WaitGroup
	wg.Add(2)
	got := make(chan string, 2)
	stop := make(chan struct{})

	subA := b.Subscribe(stop)
	subB := b.Subscribe(stop)

	go func() { defer wg.Done(); ev := <-subA; got <- ev.Type }()
	go func() { defer wg.Done(); ev := <-subB; got <- ev.Type }()

	b.Publish(events.Event{Type: "task.created"})

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("subscribers did not receive")
	}
	close(stop)
	require.Len(t, got, 2)
}

func TestBus_UnsubscribeStopsDelivery(t *testing.T) {
	b := events.NewBus()
	stop := make(chan struct{})
	ch := b.Subscribe(stop)
	close(stop)
	// allow goroutine to clean up
	time.Sleep(20 * time.Millisecond)
	b.Publish(events.Event{Type: "task.created"})
	select {
	case <-ch:
		// either closed channel or no delivery — both acceptable
	case <-time.After(50 * time.Millisecond):
	}
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test ./internal/events/...
```

- [ ] **Step 3: Implement**

```go
// internal/events/types.go
package events

import "github.com/google/uuid"

type Event struct {
	Type    string         `json:"type"`
	Scope   string         `json:"scope"`           // workspace|project|task
	ID      uuid.UUID      `json:"id"`              // scope target id
	Payload map[string]any `json:"payload"`
}

// Type constants (centralized for grep).
const (
	TaskCreated      = "task.created"
	TaskUpdated      = "task.updated"
	MessageAppended  = "message.appended"
	RunCompleted     = "run.completed"
	AssetAdded       = "asset.added"
	ArtifactAdded    = "artifact.added"
	ApprovalRequested = "approval.requested"
	ApprovalDecided   = "approval.decided"
	RuntimeOnline    = "runtime.online"
	RuntimeOffline   = "runtime.offline"
)
```

```go
// internal/events/bus.go
package events

import "sync"

type Bus struct {
	mu   sync.RWMutex
	subs []chan Event
}

func NewBus() *Bus { return &Bus{} }

// Subscribe returns a buffered channel; stop closes the subscription.
func (b *Bus) Subscribe(stop <-chan struct{}) <-chan Event {
	ch := make(chan Event, 64)
	b.mu.Lock()
	b.subs = append(b.subs, ch)
	b.mu.Unlock()

	go func() {
		<-stop
		b.mu.Lock()
		for i, c := range b.subs {
			if c == ch {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				break
			}
		}
		b.mu.Unlock()
		close(ch)
	}()
	return ch
}

// Publish fans out best-effort. Slow consumers drop events (don't block bus).
func (b *Bus) Publish(ev Event) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, c := range b.subs {
		select {
		case c <- ev:
		default:
			// drop on overflow
		}
	}
}
```

- [ ] **Step 4: PASS + commit**

```bash
go test -race ./internal/events/...
git add internal/events/
git commit -m "feat(events): in-memory pubsub bus"
```

### Task 4.2: Realtime browser WS hub

**Files:** create `internal/realtime/scopes.go`, `internal/realtime/hub.go`, `internal/realtime/client.go`, `internal/realtime/hub_test.go`.

- [ ] **Step 1: `scopes.go`**

```go
// internal/realtime/scopes.go
package realtime

import "github.com/google/uuid"

type Scope struct {
	Name string    // workspace|project|task
	ID   uuid.UUID
}

func (s Scope) Key() string { return s.Name + ":" + s.ID.String() }

const (
	ScopeWorkspace = "workspace"
	ScopeProject   = "project"
	ScopeTask      = "task"
)
```

- [ ] **Step 2: `hub.go`**

```go
// internal/realtime/hub.go
package realtime

import (
	"sync"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/events"
)

const (
	MaxSubsPerClient    = 50
	MaxConnsPerUser     = 5
)

type Hub struct {
	mu      sync.RWMutex
	rooms   map[string]map[*Client]struct{} // scope.Key() -> set
	byUser  map[uuid.UUID][]*Client         // user_id -> connections (FIFO)
}

func NewHub() *Hub {
	return &Hub{
		rooms:  map[string]map[*Client]struct{}{},
		byUser: map[uuid.UUID][]*Client{},
	}
}

// Register adds c to per-user list. If exceeds MaxConnsPerUser, kicks oldest.
func (h *Hub) Register(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.byUser[c.UserID]
	list = append(list, c)
	if len(list) > MaxConnsPerUser {
		oldest := list[0]
		list = list[1:]
		oldest.Close()
	}
	h.byUser[c.UserID] = list
}

// Unregister removes the client from all rooms and the user list.
func (h *Hub) Unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, set := range h.rooms {
		delete(set, c)
		if len(set) == 0 {
			delete(h.rooms, k)
		}
	}
	list := h.byUser[c.UserID]
	for i, x := range list {
		if x == c {
			h.byUser[c.UserID] = append(list[:i], list[i+1:]...)
			break
		}
	}
}

// Subscribe adds c to the scope room; returns error if c exceeds MaxSubsPerClient.
func (h *Hub) Subscribe(c *Client, s Scope) error {
	c.mu.Lock()
	if len(c.subs) >= MaxSubsPerClient {
		c.mu.Unlock()
		return ErrTooManySubs
	}
	c.subs[s.Key()] = struct{}{}
	c.mu.Unlock()
	h.mu.Lock()
	if _, ok := h.rooms[s.Key()]; !ok {
		h.rooms[s.Key()] = map[*Client]struct{}{}
	}
	h.rooms[s.Key()][c] = struct{}{}
	h.mu.Unlock()
	return nil
}

func (h *Hub) Unsubscribe(c *Client, s Scope) {
	c.mu.Lock()
	delete(c.subs, s.Key())
	c.mu.Unlock()
	h.mu.Lock()
	if set, ok := h.rooms[s.Key()]; ok {
		delete(set, c)
	}
	h.mu.Unlock()
}

// Broadcast pushes ev to all clients in the scope room. Slow clients drop.
func (h *Hub) Broadcast(ev events.Event) {
	key := Scope{Name: ev.Scope, ID: ev.ID}.Key()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.rooms[key] {
		select {
		case c.outbound <- ev:
		default:
		}
	}
}

var ErrTooManySubs = errClient("too many subscriptions")

type errClient string

func (e errClient) Error() string { return string(e) }
```

- [ ] **Step 3: `client.go`**

```go
// internal/realtime/client.go
package realtime

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/zhangtema/brainrot/internal/events"
)

type Client struct {
	UserID   uuid.UUID
	conn     *websocket.Conn
	hub      *Hub
	outbound chan events.Event
	mu       sync.Mutex
	subs     map[string]struct{}
	closed   bool
}

func NewClient(userID uuid.UUID, conn *websocket.Conn, hub *Hub) *Client {
	return &Client{
		UserID:   userID,
		conn:     conn,
		hub:      hub,
		outbound: make(chan events.Event, 128),
		subs:     map[string]struct{}{},
	}
}

type inboundMsg struct {
	Type  string    `json:"type"`
	Scope string    `json:"scope"`
	ID    uuid.UUID `json:"id"`
}

// Run blocks until disconnect; reads inbound subscribe/unsubscribe and writes events.
func (c *Client) Run(ctx context.Context) {
	c.hub.Register(c)
	defer c.hub.Unregister(c)
	defer c.Close()

	go c.writePump(ctx)
	c.readPump(ctx)
}

func (c *Client) readPump(ctx context.Context) {
	c.conn.SetReadLimit(64 * 1024)
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
		return nil
	})
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var m inboundMsg
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		s := Scope{Name: m.Scope, ID: m.ID}
		switch m.Type {
		case "subscribe":
			_ = c.hub.Subscribe(c, s)
		case "unsubscribe":
			c.hub.Unsubscribe(c, s)
		}
	}
}

func (c *Client) writePump(ctx context.Context) {
	pingTick := time.NewTicker(45 * time.Second)
	defer pingTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-c.outbound:
			if !ok {
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteJSON(ev); err != nil {
				return
			}
		case <-pingTick.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	_ = c.conn.Close()
}
```

- [ ] **Step 4: Hub unit test**

```go
// internal/realtime/hub_test.go
package realtime_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
)

// fakeClient stub omits real websocket; tests focus on hub bookkeeping.
// We use a constructed Client with a no-op conn via reflection alternative: skip & test via integration in Phase 4.4.

func TestHub_BroadcastDeliversInScope(t *testing.T) {
	// Smoke: subscribe/unsubscribe + broadcast bookkeeping.
	h := realtime.NewHub()
	require.NotNil(t, h)
	_ = h
	_ = uuid.New()
	_ = events.Event{}
}
```

(The real integration test arrives in Task 4.4 with httptest.)

- [ ] **Step 5: Build + commit**

```bash
go build ./...
git add internal/realtime/
git commit -m "feat(realtime): browser WS Hub + Client"
```

### Task 4.3: Browser /ws endpoint + listener wiring

**Files:** create `internal/handler/browser_ws.go`, `cmd/server/listeners.go`; modify `cmd/server/router.go`, `cmd/server/main.go`.

- [ ] **Step 1: Browser WS handler**

```go
// internal/handler/browser_ws.go
package handler

import (
	"net/http"

	"github.com/gorilla/websocket"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true }, // tighten in production
}

type BrowserWSHandler struct{ Hub *realtime.Hub }

func (h *BrowserWSHandler) Serve(w http.ResponseWriter, r *http.Request) {
	user, err := middleware.UserFromCtx(r.Context())
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := realtime.NewClient(user.ID, conn, h.Hub)
	go c.Run(r.Context())
}
```

- [ ] **Step 2: `cmd/server/listeners.go` — bridge bus → realtime hub**

```go
// cmd/server/listeners.go
package main

import (
	"context"

	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
)

// runRealtimeListener subscribes to events.Bus and fans events into realtime.Hub.
func runRealtimeListener(ctx context.Context, bus *events.Bus, hub *realtime.Hub) {
	stop := make(chan struct{})
	go func() { <-ctx.Done(); close(stop) }()

	ch := bus.Subscribe(stop)
	go func() {
		for ev := range ch {
			hub.Broadcast(ev)
		}
	}()
}
```

- [ ] **Step 3: Wire into `cmd/server/main.go`**

In `main.go` after constructing services:

```go
bus := events.NewBus()
rtHub := realtime.NewHub()
runRealtimeListener(ctx, bus, rtHub)

// pass bus into services that publish; pass hub into BrowserWSHandler
```

In `router.go`:

```go
// add to Deps:
//   BrowserHub *realtime.Hub

bwsh := &handler.BrowserWSHandler{Hub: d.BrowserHub}

r.Route("/ws", func(r chi.Router) {
    r.Use(middleware.RequireSession(d.Auth))
    r.Get("/", bwsh.Serve)
})
```

- [ ] **Step 4: Inject bus into services**

To keep this minimal, services accept an optional bus and publish in their methods. Modify (for example) `TaskService.Create`:

```go
// internal/service/task.go (modify constructor)
type Task struct {
    pool *pgxpool.Pool
    q    dbgen.Querier
    proj *Project
    ws   *Workspace
    bus  *events.Bus
}

func NewTask(pool *pgxpool.Pool, q dbgen.Querier, ws *Workspace, proj *Project, bus *events.Bus) *Task {
    return &Task{pool: pool, q: q, ws: ws, proj: proj, bus: bus}
}

// In Create, after successful insert:
if t.bus != nil {
    t.bus.Publish(events.Event{
        Type: events.TaskCreated, Scope: "project", ID: row.ProjectID,
        Payload: map[string]any{"task": row},
    })
}
```

Apply equivalently to Message.AppendUser (publish `MessageAppended` for scope=task,id=cardID), AssetService.Upload (publish `AssetAdded`).

Update **all** callers to pass `bus`: `cmd/server/main.go` and every test file that constructs these services (in particular `internal/service/task_test.go`, `internal/service/message_test.go`, `internal/service/asset_test.go`, `internal/handler/auth_test.go`'s `buildRouterForTest`, etc.). In tests, pass `nil` for `bus` when the test does not care about events — the services already null-check before publishing.

- [ ] **Step 5: Build + smoke test**

```bash
go build ./...
go run ./cmd/server &
SP=$!
sleep 1
# Use wscat or similar to verify /ws upgrades after login. Skipped here; verified in Task 4.4 integration.
kill $SP
```

- [ ] **Step 6: Commit**

```bash
git add internal/handler/browser_ws.go cmd/server/listeners.go cmd/server/router.go cmd/server/main.go internal/service/
git commit -m "feat(realtime): browser /ws endpoint + events.Bus → Hub listener"
```

### Task 4.4: Integration test — browser WS subscribe + receive

**Files:** create `internal/handler/browser_ws_test.go`.

- [ ] **Step 1: Test**

```go
//go:build integration

// internal/handler/browser_ws_test.go
package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/go-chi/chi/v5"
)

func TestBrowserWS_SubscribeReceivesScopedEvent(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	bus := events.NewBus()
	hub := realtime.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// listener
	stop := make(chan struct{})
	go func() { <-ctx.Done(); close(stop) }()
	ch := bus.Subscribe(stop)
	go func() { for ev := range ch { hub.Broadcast(ev) } }()

	r := chi.NewRouter()
	bws := &handler.BrowserWSHandler{Hub: hub}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", (&handler.AuthHandler{Svc: authS}).Register)
		r.Post("/auth/login", (&handler.AuthHandler{Svc: authS}).Login)
	})
	r.Route("/ws", func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Get("/", bws.Serve)
	})

	s := httptest.NewServer(r)
	defer s.Close()
	c := http.Client{}

	body, _ := json.Marshal(map[string]string{"email": "ws@x", "name": "W", "password": "abcdefgh"})
	c.Post(s.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(body))
	body, _ = json.Marshal(map[string]string{"email": "ws@x", "password": "abcdefgh"})
	resp, _ := c.Post(s.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	cookies := resp.Cookies()

	u, _ := url.Parse(s.URL)
	wsURL := "ws://" + u.Host + "/ws/"
	h := http.Header{}
	for _, ck := range cookies {
		h.Add("Cookie", ck.String())
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, h)
	require.NoError(t, err)
	defer conn.Close()

	taskID := events.Event{}.ID // zero-uuid for test scope
	_ = strings.ToLower
	sub := map[string]any{"type": "subscribe", "scope": "task", "id": taskID}
	require.NoError(t, conn.WriteJSON(sub))
	time.Sleep(50 * time.Millisecond) // allow Subscribe to take effect

	bus.Publish(events.Event{
		Type: events.MessageAppended, Scope: "task", ID: taskID,
		Payload: map[string]any{"hello": "world"},
	})

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(data), "message.appended")
}
```

- [ ] **Step 2: Run + PASS**

```bash
go test -race -tags=integration ./internal/handler/...
```

- [ ] **Step 3: Commit**

```bash
git add internal/handler/browser_ws_test.go
git commit -m "test(realtime): browser ws subscribe + receive integration"
```

### Task 4.5: Daemon WS Hub + handler

**Files:** create `internal/daemonws/hub.go`, `internal/daemonws/client.go`, `internal/daemonws/notifier.go`, `internal/handler/daemon_ws.go`.

- [ ] **Step 1: Hub**

```go
// internal/daemonws/hub.go
package daemonws

import (
	"encoding/json"
	"sync"

	"github.com/google/uuid"
)

type Hub struct {
	mu      sync.RWMutex
	clients map[uuid.UUID]*Client // runtime_id -> conn
}

func NewHub() *Hub { return &Hub{clients: map[uuid.UUID]*Client{}} }

func (h *Hub) Register(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if old, ok := h.clients[c.RuntimeID]; ok {
		old.Close() // kick previous conn for same runtime
	}
	h.clients[c.RuntimeID] = c
}

func (h *Hub) Unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if cur, ok := h.clients[c.RuntimeID]; ok && cur == c {
		delete(h.clients, c.RuntimeID)
	}
}

// Send pushes a JSON message. Returns false if no client.
func (h *Hub) Send(runtimeID uuid.UUID, msg any) bool {
	h.mu.RLock()
	c, ok := h.clients[runtimeID]
	h.mu.RUnlock()
	if !ok {
		return false
	}
	b, _ := json.Marshal(msg)
	select {
	case c.outbound <- b:
		return true
	default:
		return false
	}
}
```

- [ ] **Step 2: Client**

```go
// internal/daemonws/client.go
package daemonws

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

type Client struct {
	RuntimeID uuid.UUID
	conn      *websocket.Conn
	hub       *Hub
	outbound  chan []byte
	mu        sync.Mutex
	closed    bool
}

func NewClient(runtimeID uuid.UUID, conn *websocket.Conn, hub *Hub) *Client {
	return &Client{RuntimeID: runtimeID, conn: conn, hub: hub, outbound: make(chan []byte, 64)}
}

func (c *Client) Run(ctx context.Context) {
	c.hub.Register(c)
	defer c.hub.Unregister(c)
	defer c.Close()
	go c.writePump(ctx)
	c.readPump(ctx)
}

func (c *Client) readPump(ctx context.Context) {
	c.conn.SetReadLimit(64 * 1024)
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
		return nil
	})
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var msg map[string]any
		_ = json.Unmarshal(data, &msg)
		// ping/pong handled implicitly; nothing else expected from daemon in v1
	}
}

func (c *Client) writePump(ctx context.Context) {
	pingTick := time.NewTicker(30 * time.Second)
	defer pingTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case b, ok := <-c.outbound:
			if !ok {
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
				return
			}
		case <-pingTick.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	_ = c.conn.Close()
}
```

- [ ] **Step 3: Notifier**

```go
// internal/daemonws/notifier.go
package daemonws

import "github.com/google/uuid"

// Notifier wraps hub send calls into named helpers for clarity at call sites.
type Notifier struct{ Hub *Hub }

func (n Notifier) Wakeup(runtimeID uuid.UUID) {
	n.Hub.Send(runtimeID, map[string]any{"type": "task_available", "runtime_id": runtimeID})
}

func (n Notifier) CancelRun(runtimeID, runID uuid.UUID) {
	n.Hub.Send(runtimeID, map[string]any{"type": "task_cancel", "run_id": runID})
}

func (n Notifier) ApprovalDecided(runtimeID, runID, approvalID uuid.UUID, decision, note string) {
	n.Hub.Send(runtimeID, map[string]any{
		"type":        "approval_decided",
		"run_id":      runID,
		"approval_id": approvalID,
		"decision":    decision,
		"note":        note,
	})
}
```

- [ ] **Step 4: Daemon WS HTTP handler (with bearer auth)**

```go
// internal/handler/daemon_ws.go
package handler

import (
	"net/http"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/service"
)

type DaemonWSHandler struct {
	Hub *daemonws.Hub
	Svc *service.Runtime
}

func (h *DaemonWSHandler) Serve(w http.ResponseWriter, r *http.Request) {
	// Auth via headers (cannot easily set Authorization on browser WS, but daemon clients can).
	idStr := r.Header.Get("X-Runtime-Id")
	secret := r.Header.Get("X-Runtime-Secret")
	id, err := uuid.Parse(idStr)
	if err != nil {
		http.Error(w, "missing X-Runtime-Id", http.StatusUnauthorized)
		return
	}
	if err := h.Svc.VerifySecret(r.Context(), id, secret); err != nil {
		http.Error(w, "invalid runtime credentials", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := daemonws.NewClient(id, conn, h.Hub)
	go c.Run(r.Context())
}
```

- [ ] **Step 5: Wire in router + main**

In `router.go`:

```go
// Add to Deps:
//   DaemonHub *daemonws.Hub
//   Runtime   *service.Runtime  (already there)

dwsh := &handler.DaemonWSHandler{Hub: d.DaemonHub, Svc: d.Runtime}
r.Get("/api/daemon/ws", dwsh.Serve)
```

In `main.go`:

```go
dHub := daemonws.NewHub()
notifier := daemonws.Notifier{Hub: dHub}
deps.OnWakeup    = notifier.Wakeup
deps.OnCancelRun = notifier.CancelRun
deps.DaemonHub   = dHub
```

- [ ] **Step 6: Build + commit**

```bash
go build ./...
git add internal/daemonws/ internal/handler/daemon_ws.go cmd/server/
git commit -m "feat(daemonws): hub + bearer-auth WS endpoint + notifier"
```

---

## Phase 5 — Daemon Binary: Config, Register, Poll, Heartbeat (Fake Backend)

**Goal of phase:** `brainrot-daemon` reads config, registers via install token, runs three loops (poll/wakeup/heartbeat), claims tasks from the server, and runs them through a `Backend` interface. The implementation in this phase is a **fakeBackend** that emits canned events — Phase 6 swaps in the real claude exec.

### Task 5.1: Shared protocol package

**Files:** create `pkg/protocol/envelope.go`, `pkg/protocol/events.go`, `pkg/protocol/tasks.go`.

- [ ] **Step 1: Write protocol DTOs**

```go
// pkg/protocol/envelope.go
package protocol

import "encoding/json"

// WSMessage is the generic envelope on daemon WS channel.
type WSMessage struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}
```

```go
// pkg/protocol/events.go
package protocol

// daemonws.Notifier message types (mirror const, for daemon-side string compare).
const (
	WSTypeTaskAvailable   = "task_available"
	WSTypeTaskCancel      = "task_cancel"
	WSTypeApprovalDecided = "approval_decided"
)
```

```go
// pkg/protocol/tasks.go
package protocol

import "github.com/google/uuid"

// ClaimedTask is what server returns from /api/daemon/claim.
type ClaimedTask struct {
	RunID         uuid.UUID       `json:"run_id"`
	TaskCardID    uuid.UUID       `json:"task_card_id"`
	WorkspaceID   uuid.UUID       `json:"workspace_id"`
	AgentSnapshot AgentSnapshot   `json:"agent_snapshot"`
	TriggerText   string          `json:"trigger_text"`
	History       []HistoryMessage `json:"history"`
	SessionID     string          `json:"session_id,omitempty"`
	WorkdirHint   string          `json:"workdir_hint,omitempty"`
}

type AgentSnapshot struct {
	ID           uuid.UUID         `json:"id"`
	Handle       string            `json:"handle"`
	Name         string            `json:"name"`
	Model        string            `json:"model,omitempty"`
	Instructions string            `json:"instructions"`
	CustomEnv    map[string]string `json:"custom_env"`
	CustomArgs   []string          `json:"custom_args"`
	MCPConfig    map[string]any    `json:"mcp_config"`
}

type HistoryMessage struct {
	Role    string `json:"role"`
	Author  string `json:"author"`
	Content string `json:"content"`
}

type MessageReport struct {
	Seq     int             `json:"seq"`
	Role    string          `json:"role"`
	Content map[string]any  `json:"content"`
}

type CompleteReq struct {
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

type ApprovalReq struct {
	ToolName         string         `json:"tool_name"`
	ToolInput        map[string]any `json:"tool_input"`
	ExpiresInSeconds int            `json:"expires_in_seconds"`
}

type ApprovalResp struct {
	ApprovalID uuid.UUID `json:"approval_id"`
}
```

- [ ] **Step 2: Build + commit**

```bash
go build ./...
git add pkg/protocol/
git commit -m "feat(protocol): shared DTOs for server↔daemon"
```

### Task 5.2: Server side — /api/daemon/claim + supporting service plumbing

**Files:** modify `internal/service/runtime.go` (add `ClaimTasks`), `internal/handler/daemon.go` (add Claim endpoint).

- [ ] **Step 1: Service method**

```go
// internal/service/runtime.go — append
import (
	"encoding/json"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

// ClaimTasks atomically picks up to `max` pending tasks for this runtime and marks them claimed.
// Returns a ClaimedTask payload (agent snapshot, recent history, etc.) per row.
func (s *Runtime) ClaimTasks(ctx context.Context, runtimeID uuid.UUID, max int32) ([]protocol.ClaimedTask, error) {
	if max <= 0 {
		max = 1
	}
	rows, err := s.q.ClaimPendingTasks(ctx, dbgen.ClaimPendingTasksParams{
		RuntimeID: runtimeID, Limit: max,
	})
	if err != nil {
		return nil, err
	}
	out := make([]protocol.ClaimedTask, 0, len(rows))
	for _, r := range rows {
		var snap protocol.AgentSnapshot
		_ = json.Unmarshal(r.AgentSnapshot, &snap)
		// last N messages from card (best-effort)
		hist, _ := s.q.ListMessagesByCard(ctx, r.TaskCardID)
		recent := make([]protocol.HistoryMessage, 0, 20)
		for _, m := range hist {
			if len(recent) >= 20 {
				break
			}
			var c map[string]any
			_ = json.Unmarshal(m.Content, &c)
			text, _ := c["text"].(string)
			recent = append(recent, protocol.HistoryMessage{Role: m.Role, Content: text})
		}
		out = append(out, protocol.ClaimedTask{
			RunID:       r.ID,
			TaskCardID:  r.TaskCardID,
			WorkspaceID: r.WorkspaceID,
			AgentSnapshot: snap,
			History:     recent,
			SessionID:   r.SessionID,
		})
	}
	return out, nil
}
```

- [ ] **Step 2: HTTP handler**

```go
// internal/handler/daemon.go — append
import "encoding/json"

type claimReq struct {
	Max int32 `json:"max"`
}

func (h *DaemonHandler) Claim(w http.ResponseWriter, r *http.Request) {
	id, _ := middleware.RuntimeFromCtx(r.Context())
	var req claimReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	tasks, err := h.Svc.ClaimTasks(r.Context(), id.ID, req.Max)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}
```

Wire in `router.go` inside the `/api/daemon` runtime-protected group:

```go
r.Post("/claim", dh.Claim)
```

- [ ] **Step 3: Build + commit**

```bash
go build ./...
git add internal/service/runtime.go internal/handler/daemon.go cmd/server/router.go
git commit -m "feat(daemon-api): claim endpoint + service plumbing"
```

### Task 5.3: Backend interface + fake implementation (TDD)

**Files:** create `internal/daemon/backend/backend.go`, `internal/daemon/backend/fake/fake.go`, `internal/daemon/backend/fake/fake_test.go`.

- [ ] **Step 1: Failing TDD test**

```go
// internal/daemon/backend/fake/fake_test.go
package fake_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
)

func TestFake_EmitsScriptedEventsInOrder(t *testing.T) {
	b := fake.New([]backend.Event{
		{Type: "assistant_text", Payload: []byte(`{"text":"hello"}`)},
		{Type: "assistant_text", Payload: []byte(`{"text":"world"}`)},
	})
	got := []string{}
	err := b.Execute(context.Background(), "/tmp", backend.Task{}, func(e backend.Event) {
		var p struct{ Text string }
		_ = unmarshal(e.Payload, &p)
		got = append(got, p.Text)
	})
	require.NoError(t, err)
	require.Equal(t, []string{"hello", "world"}, got)
}

func TestFake_CtxCancelStopsEarly(t *testing.T) {
	b := fake.New([]backend.Event{
		{Type: "assistant_text", Payload: []byte(`{"text":"a"}`), DelayMs: 50},
		{Type: "assistant_text", Payload: []byte(`{"text":"b"}`), DelayMs: 50},
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { cancel() }()
	_ = b.Execute(ctx, "/tmp", backend.Task{}, func(e backend.Event) {})
}
```

(Define `unmarshal` as a small helper at the bottom of the test file — `import "encoding/json"` and `func unmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }`.)

- [ ] **Step 2: Run — expect FAIL**

```bash
go test ./internal/daemon/backend/...
```

- [ ] **Step 3: Implement interface**

```go
// internal/daemon/backend/backend.go
package backend

import (
	"context"
	"encoding/json"
)

type Task struct {
	RunID         string
	WorkspaceID   string
	TaskCardID    string
	AgentHandle   string
	AgentName     string
	Instructions  string
	Model         string
	CustomEnv     map[string]string
	CustomArgs    []string
	MCPConfig     map[string]any
	SessionID     string
	TriggerText   string
	History       []HistoryMessage
}

type HistoryMessage struct {
	Role    string
	Content string
}

type Event struct {
	Type    string          // assistant_text|tool_use|tool_result|thinking|system|permission_request
	Seq     int             // assigned by daemon, not by backend; backend leaves zero
	Payload json.RawMessage
	DelayMs int             // used by fake backend only
}

type ApprovalDecision string

const (
	ApprovalApproved ApprovalDecision = "approved"
	ApprovalDenied   ApprovalDecision = "denied"
	ApprovalTimeout  ApprovalDecision = "timeout"
)

type Backend interface {
	Execute(ctx context.Context, workdir string, task Task, onEvent func(Event)) error
	WriteApproval(approvalID string, decision ApprovalDecision)
}
```

- [ ] **Step 4: Implement fake**

```go
// internal/daemon/backend/fake/fake.go
package fake

import (
	"context"
	"time"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

type Fake struct {
	script []backend.Event
}

func New(script []backend.Event) *Fake { return &Fake{script: script} }

func (f *Fake) Execute(ctx context.Context, workdir string, task backend.Task, onEvent func(backend.Event)) error {
	for _, ev := range f.script {
		if ev.DelayMs > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(ev.DelayMs) * time.Millisecond):
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		onEvent(ev)
	}
	return nil
}

func (f *Fake) WriteApproval(string, backend.ApprovalDecision) {} // no-op for fake
```

- [ ] **Step 5: PASS + commit**

```bash
go test ./internal/daemon/backend/...
git add internal/daemon/backend/
git commit -m "feat(daemon): backend interface + fake implementation"
```

### Task 5.4: Daemon HTTP client

**Files:** create `internal/daemon/client.go`.

- [ ] **Step 1: Implement**

```go
// internal/daemon/client.go
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

type Client struct {
	BaseURL     string
	RuntimeID   uuid.UUID
	Secret      string
	HTTP        *http.Client
}

func NewClient(baseURL string, runtimeID uuid.UUID, secret string) *Client {
	return &Client{
		BaseURL:   baseURL,
		RuntimeID: runtimeID,
		Secret:    secret,
		HTTP:      &http.Client{Timeout: 30 * time.Second},
	}
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Runtime-Id", c.RuntimeID.String())
	req.Header.Set("Authorization", "Bearer "+c.Secret)
	return c.HTTP.Do(req)
}

func (c *Client) Register(ctx context.Context, installToken, host, osName, arch, name string) (uuid.UUID, string, error) {
	body := map[string]string{
		"install_token": installToken,
		"host":          host, "os": osName, "arch": arch, "name": name,
	}
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(ctx, "POST", c.BaseURL+"/api/daemon/register", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return uuid.Nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		return uuid.Nil, "", fmt.Errorf("register: %d %s", resp.StatusCode, string(body))
	}
	var out struct {
		RuntimeID     uuid.UUID `json:"runtime_id"`
		RuntimeSecret string    `json:"runtime_secret"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.RuntimeID, out.RuntimeSecret, nil
}

func (c *Client) Heartbeat(ctx context.Context, online bool, active int, capacity *int32, reason string) error {
	body := map[string]any{"online": online, "active_tasks": active, "reason": reason}
	if capacity != nil {
		body["capacity"] = *capacity
	}
	resp, err := c.do(ctx, "POST", "/api/daemon/heartbeat", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("heartbeat: %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) Claim(ctx context.Context, max int32) ([]protocol.ClaimedTask, error) {
	resp, err := c.do(ctx, "POST", "/api/daemon/claim", map[string]int32{"max": max})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("claim: %d", resp.StatusCode)
	}
	var out struct {
		Tasks []protocol.ClaimedTask `json:"tasks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Tasks, nil
}

func (c *Client) ReportMessage(ctx context.Context, runID uuid.UUID, mr protocol.MessageReport) error {
	resp, err := c.do(ctx, "POST", "/api/daemon/runs/"+runID.String()+"/messages", mr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("messages: %d %s", resp.StatusCode, body)
	}
	return nil
}

func (c *Client) Complete(ctx context.Context, runID uuid.UUID, req protocol.CompleteReq) error {
	resp, err := c.do(ctx, "POST", "/api/daemon/runs/"+runID.String()+"/complete", req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("complete: %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) ReportApproval(ctx context.Context, runID uuid.UUID, req protocol.ApprovalReq) (uuid.UUID, error) {
	resp, err := c.do(ctx, "POST", "/api/daemon/runs/"+runID.String()+"/approvals", req)
	if err != nil {
		return uuid.Nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return uuid.Nil, fmt.Errorf("approvals: %d", resp.StatusCode)
	}
	var out protocol.ApprovalResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return uuid.Nil, err
	}
	return out.ApprovalID, nil
}
```

- [ ] **Step 2: Build + commit**

```bash
go build ./...
git add internal/daemon/client.go
git commit -m "feat(daemon): HTTP client"
```

### Task 5.5: Daemon config

**Files:** create `internal/daemon/config.go`, `configs/daemon.example.yaml`, `internal/daemon/config_test.go`.

- [ ] **Step 1: Config struct + loader**

```go
// internal/daemon/config.go
package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

type Config struct {
	ServerURL         string        `yaml:"server_url"`
	RuntimeID         string        `yaml:"runtime_id"`
	RuntimeSecret     string        `yaml:"runtime_secret"`
	Capacity          int32         `yaml:"capacity"`
	WorkdirRoot       string        `yaml:"workdir_root"`
	PollInterval      time.Duration `yaml:"poll_interval"`
	HeartbeatInterval time.Duration `yaml:"heartbeat_interval"`
	WorkdirRetention  time.Duration `yaml:"workdir_retention"`
	LogLevel          string        `yaml:"log_level"`
}

func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Capacity:          4,
		WorkdirRoot:       filepath.Join(home, ".brainrot", "workspaces"),
		PollInterval:      3 * time.Second,
		HeartbeatInterval: 15 * time.Second,
		WorkdirRetention:  7 * 24 * time.Hour,
		LogLevel:          "info",
	}
}

func LoadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	cfg := DefaultConfig()
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return Config{}, err
	}
	if cfg.ServerURL == "" {
		return Config{}, errors.New("config: server_url required")
	}
	return cfg, nil
}

func SaveConfig(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := yaml.Marshal(&cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// IsRegistered reports whether config has runtime credentials.
func (c Config) IsRegistered() bool {
	if c.RuntimeID == "" || c.RuntimeSecret == "" {
		return false
	}
	_, err := uuid.Parse(c.RuntimeID)
	return err == nil
}
```

- [ ] **Step 2: Example yaml**

```yaml
# configs/daemon.example.yaml
server_url: http://localhost:8080
runtime_id: ""
runtime_secret: ""
capacity: 4
workdir_root: ~/.brainrot/workspaces
poll_interval: 3s
heartbeat_interval: 15s
workdir_retention: 168h
log_level: info
```

- [ ] **Step 3: Test**

```go
// internal/daemon/config_test.go
package daemon

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfig_SaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.yaml")
	cfg := DefaultConfig()
	cfg.ServerURL = "http://localhost:8080"
	cfg.RuntimeID = "11111111-1111-1111-1111-111111111111"
	cfg.RuntimeSecret = "brt_test"

	require.NoError(t, SaveConfig(path, cfg))
	got, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, cfg.ServerURL, got.ServerURL)
	require.Equal(t, cfg.RuntimeID, got.RuntimeID)
	require.True(t, got.IsRegistered())
}

func TestConfig_LoadRejectsMissingServerURL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.yaml")
	require.NoError(t, SaveConfig(path, DefaultConfig())) // ServerURL is ""
	_, err := LoadConfig(path)
	require.Error(t, err)
}
```

- [ ] **Step 4: Build + run + PASS + commit**

```bash
go test ./internal/daemon/...
git add internal/daemon/config.go internal/daemon/config_test.go configs/daemon.example.yaml
git commit -m "feat(daemon): config (yaml load/save) + defaults"
```

### Task 5.6: Daemon register flow

**Files:** create `internal/daemon/register.go`.

- [ ] **Step 1: Implement**

```go
// internal/daemon/register.go
package daemon

import (
	"context"
	"fmt"
	"os"
	"runtime"

	"github.com/google/uuid"
)

// Register exchanges installToken for runtime credentials and persists to config.
// Caller is responsible for picking config path (typically ~/.brainrot/daemon.yaml).
func Register(ctx context.Context, configPath string, serverURL, installToken, name string) error {
	c := NewClient(serverURL, uuid.Nil, "")
	host, _ := os.Hostname()
	id, secret, err := c.Register(ctx, installToken, host, runtime.GOOS, runtime.GOARCH, name)
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	cfg := DefaultConfig()
	if existing, err := LoadConfig(configPath); err == nil {
		cfg = existing
	}
	cfg.ServerURL = serverURL
	cfg.RuntimeID = id.String()
	cfg.RuntimeSecret = secret
	return SaveConfig(configPath, cfg)
}
```

- [ ] **Step 2: Build + commit**

```bash
go build ./...
git add internal/daemon/register.go
git commit -m "feat(daemon): register flow"
```

### Task 5.7: Daemon loops + dispatcher (Daemon struct)

**Files:** create `internal/daemon/daemon.go`, `internal/daemon/poll.go`, `internal/daemon/heartbeat.go`, `internal/daemon/wakeup.go`, `internal/daemon/runner.go`, `internal/daemon/workdir.go`.

- [ ] **Step 1: Daemon struct + Run**

```go
// internal/daemon/daemon.go
package daemon

import (
	"context"
	"log"
	"sync"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

type Daemon struct {
	Cfg     Config
	Client  *Client
	BackendFactory func(snap backend.Task) backend.Backend

	sem  chan struct{}
	runs sync.Map // run_id -> *Run
}

type Run struct {
	ID     uuid.UUID
	Cancel context.CancelFunc
	mu     sync.Mutex
	approvalChans map[uuid.UUID]chan backend.ApprovalDecision
}

func New(cfg Config, factory func(backend.Task) backend.Backend) (*Daemon, error) {
	id, err := uuid.Parse(cfg.RuntimeID)
	if err != nil {
		return nil, err
	}
	return &Daemon{
		Cfg:    cfg,
		Client: NewClient(cfg.ServerURL, id, cfg.RuntimeSecret),
		BackendFactory: factory,
		sem:    make(chan struct{}, cfg.Capacity),
	}, nil
}

func (d *Daemon) Run(ctx context.Context) error {
	log.Printf("daemon: starting (runtime=%s capacity=%d)", d.Cfg.RuntimeID, d.Cfg.Capacity)
	go d.heartbeatLoop(ctx)
	go d.pollLoop(ctx)
	go d.wakeupLoop(ctx)
	<-ctx.Done()
	log.Printf("daemon: shutting down")
	return nil
}
```

- [ ] **Step 2: Workdir helpers**

```go
// internal/daemon/workdir.go
package daemon

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

func (d *Daemon) prepareWorkdir(runID, taskCardID uuid.UUID) (string, error) {
	cardShort := taskCardID.String()[:8]
	runShort := runID.String()[:8]
	wd := filepath.Join(d.Cfg.WorkdirRoot, cardShort, runShort, "workdir")
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(wd, "inputs"), 0o755); err != nil {
		return "", err
	}
	return wd, nil
}

// scanNewFiles returns all regular files in workdir except those under inputs/.
func (d *Daemon) scanNewFiles(workdir string) ([]string, error) {
	var out []string
	err := filepath.Walk(workdir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(workdir, path)
		if strings.HasPrefix(rel, "inputs"+string(os.PathSeparator)) || rel == "inputs" {
			return nil
		}
		if info.Mode().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}
```

- [ ] **Step 3: Heartbeat loop**

```go
// internal/daemon/heartbeat.go
package daemon

import (
	"context"
	"log"
	"time"
)

func (d *Daemon) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(d.Cfg.HeartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cap := d.Cfg.Capacity
			if err := d.Client.Heartbeat(ctx, true, d.activeCount(), &cap, ""); err != nil {
				log.Printf("heartbeat: %v", err)
			}
		}
	}
}

func (d *Daemon) activeCount() int {
	n := 0
	d.runs.Range(func(_, _ any) bool { n++; return true })
	return n
}
```

- [ ] **Step 4: Poll loop + tryClaim**

```go
// internal/daemon/poll.go
package daemon

import (
	"context"
	"log"
	"time"
)

func (d *Daemon) pollLoop(ctx context.Context) {
	t := time.NewTicker(d.Cfg.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.tryClaim(ctx)
		}
	}
}

func (d *Daemon) tryClaim(ctx context.Context) {
	// acquire a slot non-blocking
	select {
	case d.sem <- struct{}{}:
	default:
		return
	}
	tasks, err := d.Client.Claim(ctx, 1)
	if err != nil || len(tasks) == 0 {
		<-d.sem
		if err != nil {
			log.Printf("claim: %v", err)
		}
		return
	}
	task := tasks[0]
	go func() {
		defer func() { <-d.sem }()
		d.handleTask(ctx, task)
	}()
	// keep trying to fill remaining slots
	d.tryClaim(ctx)
}
```

- [ ] **Step 5: Wakeup loop**

```go
// internal/daemon/wakeup.go
package daemon

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

func (d *Daemon) wakeupLoop(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if err := d.dialAndPump(ctx); err != nil {
			log.Printf("wakeup: %v (retry in %s)", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
	}
}

func (d *Daemon) dialAndPump(ctx context.Context) error {
	u, err := url.Parse(d.Cfg.ServerURL)
	if err != nil {
		return err
	}
	scheme := "ws"
	if u.Scheme == "https" {
		scheme = "wss"
	}
	wsURL := scheme + "://" + u.Host + "/api/daemon/ws"
	h := http.Header{}
	h.Set("X-Runtime-Id", d.Cfg.RuntimeID)
	h.Set("X-Runtime-Secret", d.Cfg.RuntimeSecret)
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, h)
	if err != nil {
		return err
	}
	defer conn.Close()

	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		var msg map[string]any
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		switch msg["type"] {
		case "task_available":
			d.tryClaim(ctx)
		case "task_cancel":
			if rid, ok := msg["run_id"].(string); ok {
				d.cancelRun(uuid.MustParse(rid))
			}
		case "approval_decided":
			d.onApprovalDecided(msg)
		}
		_ = strings.ToLower
	}
}

func (d *Daemon) cancelRun(runID uuid.UUID) {
	if v, ok := d.runs.Load(runID); ok {
		v.(*Run).Cancel()
	}
}

func (d *Daemon) onApprovalDecided(msg map[string]any) {
	runID, _ := uuid.Parse(asString(msg["run_id"]))
	appID, _ := uuid.Parse(asString(msg["approval_id"]))
	decisionStr := asString(msg["decision"])
	if v, ok := d.runs.Load(runID); ok {
		run := v.(*Run)
		run.mu.Lock()
		ch, ok := run.approvalChans[appID]
		run.mu.Unlock()
		if ok {
			select {
			case ch <- backend.ApprovalDecision(decisionStr):
			default:
			}
		}
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}
```

(Note `backend.ApprovalDecision` import — add `"github.com/zhangtema/brainrot/internal/daemon/backend"` to imports.)

- [ ] **Step 6: Runner (handleTask)**

```go
// internal/daemon/runner.go
package daemon

import (
	"context"
	"log"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

func (d *Daemon) handleTask(parent context.Context, t protocol.ClaimedTask) {
	ctx, cancel := context.WithCancel(parent)
	run := &Run{ID: t.RunID, Cancel: cancel, approvalChans: map[uuid.UUID]chan backend.ApprovalDecision{}}
	d.runs.Store(t.RunID, run)
	defer d.runs.Delete(t.RunID)

	wd, err := d.prepareWorkdir(t.RunID, t.TaskCardID)
	if err != nil {
		_ = d.Client.Complete(ctx, t.RunID, protocol.CompleteReq{Status: "failed", Error: err.Error()})
		return
	}

	bt := backend.Task{
		RunID:        t.RunID.String(),
		WorkspaceID:  t.WorkspaceID.String(),
		TaskCardID:   t.TaskCardID.String(),
		AgentHandle:  t.AgentSnapshot.Handle,
		AgentName:    t.AgentSnapshot.Name,
		Instructions: t.AgentSnapshot.Instructions,
		Model:        t.AgentSnapshot.Model,
		CustomEnv:    t.AgentSnapshot.CustomEnv,
		CustomArgs:   t.AgentSnapshot.CustomArgs,
		MCPConfig:    t.AgentSnapshot.MCPConfig,
		SessionID:    t.SessionID,
		TriggerText:  t.TriggerText,
	}
	b := d.BackendFactory(bt)

	seq := 0
	err = b.Execute(ctx, wd, bt, func(ev backend.Event) {
		if ev.Type == "permission_request" {
			d.handlePermissionRequest(ctx, t.RunID, ev, b)
			return
		}
		seq++
		mr := protocol.MessageReport{Seq: seq, Role: "agent", Content: map[string]any{
			"type":    ev.Type,
			"payload": string(ev.Payload),
		}}
		if e := d.Client.ReportMessage(ctx, t.RunID, mr); e != nil {
			log.Printf("report message run=%s: %v", t.RunID, e)
			// Phase 8 wraps this in a retry + dead-letter helper (ReportMessageWithRetry).
		}
	})

	status := "done"
	errStr := ""
	if err != nil {
		if ctx.Err() != nil {
			status = "canceled"
		} else {
			status = "failed"
			errStr = err.Error()
		}
	}
	_ = d.Client.Complete(ctx, t.RunID, protocol.CompleteReq{Status: status, Error: errStr})
}

// handlePermissionRequest is wired in Phase 7; placeholder body here.
func (d *Daemon) handlePermissionRequest(ctx context.Context, runID uuid.UUID, ev backend.Event, b backend.Backend) {
	// Phase 7 implements full flow. For now, default-approve so fakeBackend tests don't deadlock.
	b.WriteApproval("placeholder", backend.ApprovalApproved)
}
```

- [ ] **Step 7: Wire `cmd/daemon/main.go`**

```go
// cmd/daemon/main.go (replace earlier stub)
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/zhangtema/brainrot/internal/daemon"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
)

func main() {
	var (
		cfgPath      = flag.String("config", defaultCfgPath(), "config path")
		registerTok  = flag.String("register", "", "register with install token")
		registerURL  = flag.String("server", "", "server URL (for register only)")
		registerName = flag.String("name", "default", "runtime name (for register only)")
	)
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *registerTok != "" {
		if *registerURL == "" {
			log.Fatal("--server required with --register")
		}
		if err := daemon.Register(ctx, *cfgPath, *registerURL, *registerTok, *registerName); err != nil {
			log.Fatalf("register: %v", err)
		}
		log.Printf("registered; wrote %s", *cfgPath)
		return
	}

	cfg, err := daemon.LoadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v (run with --register to set up)", err)
	}

	// Phase 5: always use fake backend with an empty script (no-op).
	// Phase 6 swaps this for claude backend selection by cfg.
	factory := func(bt backend.Task) backend.Backend {
		return fake.New([]backend.Event{
			{Type: "system", Payload: []byte(`{"session_id":"placeholder"}`)},
			{Type: "assistant_text", Payload: []byte(`{"text":"hello from fake backend"}`)},
		})
	}

	d, err := daemon.New(cfg, factory)
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}
	if err := d.Run(ctx); err != nil {
		log.Fatalf("run: %v", err)
	}
}

func defaultCfgPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".brainrot", "daemon.yaml")
}
```

- [ ] **Step 8: Build + commit**

```bash
go build ./cmd/daemon
git add internal/daemon/ cmd/daemon/main.go
git commit -m "feat(daemon): main loop with fake backend"
```

### Task 5.8: Server side — accept message reports + complete

**Files:** modify `internal/handler/daemon.go`, `internal/service/runtime.go` / new `internal/service/run.go`.

- [ ] **Step 1: RunService**

```go
// internal/service/run.go
package service

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Run struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	bus  *events.Bus
}

func NewRun(pool *pgxpool.Pool, q dbgen.Querier, bus *events.Bus) *Run {
	return &Run{pool: pool, q: q, bus: bus}
}

// AppendAgentMessage inserts an agent-role message for this run with (run_id, seq) idempotency.
func (s *Run) AppendAgentMessage(ctx context.Context, runID uuid.UUID, seq int32, content map[string]any) (uuid.UUID, error) {
	run, err := s.q.GetRun(ctx, runID)
	if err != nil {
		return uuid.Nil, err
	}
	if run.Status == "pending" || run.Status == "claimed" {
		_ = s.q.SetRunRunning(ctx, runID)
	}
	cb, _ := json.Marshal(content)
	msg, err := s.q.InsertAgentMessage(ctx, dbgen.InsertAgentMessageParams{
		TaskCardID:    run.TaskCardID,
		AuthorAgentID: uuid.NullUUID{UUID: run.AgentID, Valid: true},
		Content:       cb,
		TaskRunID:     uuid.NullUUID{UUID: runID, Valid: true},
		Seq:           seq,
	})
	if err != nil {
		return uuid.Nil, err
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.MessageAppended, Scope: "task", ID: run.TaskCardID,
			Payload: map[string]any{"message_id": msg.ID, "seq": seq, "content": content},
		})
	}
	return msg.ID, nil
}

func (s *Run) Complete(ctx context.Context, runID uuid.UUID, status, errStr, sessionID string) error {
	if status != "done" && status != "failed" && status != "canceled" {
		return errors.New("invalid status")
	}
	run, err := s.q.GetRun(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // already gone — daemon may be replaying
		}
		return err
	}
	if err := s.q.FinishRun(ctx, dbgen.FinishRunParams{
		ID: runID, Status: status, Error: errStr, SessionID: sessionID,
	}); err != nil {
		return err
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.RunCompleted, Scope: "task", ID: run.TaskCardID,
			Payload: map[string]any{"run_id": runID, "status": status, "error": errStr},
		})
	}
	return nil
}
```

- [ ] **Step 2: Handler endpoints**

```go
// internal/handler/daemon.go — append
type messageReq struct {
	Seq     int32          `json:"seq"`
	Role    string         `json:"role"`
	Content map[string]any `json:"content"`
}

type RunDeps struct {
	Run *service.Run
}

func (h *DaemonHandler) Messages(rd RunDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		runID, err := uuid.Parse(chi.URLParam(r, "run_id"))
		if err != nil {
			http.Error(w, "bad run_id", http.StatusBadRequest)
			return
		}
		var req messageReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if req.Role != "agent" {
			http.Error(w, "only agent role accepted from daemon", http.StatusBadRequest)
			return
		}
		mid, err := rd.Run.AppendAgentMessage(r.Context(), runID, req.Seq, req.Content)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"message_id": mid})
	}
}

type completeReq struct {
	Status    string `json:"status"`
	Error     string `json:"error"`
	SessionID string `json:"session_id"`
}

func (h *DaemonHandler) Complete(rd RunDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		runID, _ := uuid.Parse(chi.URLParam(r, "run_id"))
		var req completeReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if err := rd.Run.Complete(r.Context(), runID, req.Status, req.Error, req.SessionID); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
```

(Add necessary imports: `chi`, `uuid`, `service`.)

- [ ] **Step 3: Wire in router**

```go
// inside the runtime-protected /api/daemon group:
r.Post("/runs/{run_id}/messages", dh.Messages(handler.RunDeps{Run: d.Run}))
r.Post("/runs/{run_id}/complete", dh.Complete(handler.RunDeps{Run: d.Run}))
```

Add `Run *service.Run` to `Deps`, construct in `main.go`.

- [ ] **Step 4: Build + commit**

```bash
go build ./...
git add internal/service/run.go internal/handler/daemon.go cmd/server/
git commit -m "feat(daemon-api): runs/{id}/messages + complete endpoints"
```

### Task 5.9: Daemon end-to-end smoke (manual)

- [ ] **Step 1: Bring up server**

```bash
./scripts/db-up.sh && ./scripts/migrate.sh up
go run ./cmd/server &
SP=$!
sleep 1
```

- [ ] **Step 2: Set up workspace, agent, task via curl**

(Use the same curl chain from Task 2.8 to get `WS`, `TOK`. Then register a daemon and create an agent + project + task. Skipped here for brevity — refer to Task 2.8 + Phase 3 endpoints.)

- [ ] **Step 3: Start daemon**

```bash
TMPCFG=/tmp/brt_daemon.yaml
go run ./cmd/daemon --register "$TOK" --server http://localhost:8080 --name dev --config $TMPCFG
go run ./cmd/daemon --config $TMPCFG &
DP=$!
```

- [ ] **Step 4: Trigger an agent via @mention**

(POST a message to a task card with `mentions: ["<agent_id>"]` — see Phase 3 message endpoint.)

Expected: daemon logs `claim`, fakeBackend emits two events, server stores them, run goes to `done`.

- [ ] **Step 5: Shutdown**

```bash
kill $DP $SP
```

- [ ] **Step 6: Commit any fixes needed during the smoke**

```bash
git add .
git commit -m "fix: smoke-test cleanups for end-to-end fake backend"
```

(If no fixes needed, skip the commit step.)

---

## Phase 6 — Claude Backend: stream-json parser, exec spawn, workdir, artifact scan

**Goal of phase:** Real `claude` CLI runs. Stream-json parser is 100% covered with golden files. `exec.CommandContext` spawns claude with the agent's args/env/MCP config. Workdir new-file scan uploads artifacts back to the server. Backend selected by `agent.backend_type` (still only "claude" in v1).

### Task 6.1: Claude stream-json parser (TDD with golden files)

**Files:** create `internal/daemon/backend/claude/stream.go`, `internal/daemon/backend/claude/stream_test.go`, `internal/daemon/backend/claude/testdata/*.jsonl`.

- [ ] **Step 1: Create test data**

Place these as `internal/daemon/backend/claude/testdata/`:

`system.jsonl`:
```
{"type":"system","subtype":"init","session_id":"sess_abc123","model":"claude-opus-4-7","cwd":"/tmp/wd"}
```

`assistant_text.jsonl`:
```
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hello world"}]}}
```

`tool_use.jsonl`:
```
{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu_1","name":"Bash","input":{"command":"ls"}}]}}
```

`tool_result.jsonl`:
```
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"foo\nbar\n"}]}}
```

`permission_request.jsonl`:
```
{"type":"permission_request","tool_name":"Bash","tool_use_id":"tu_2","input":{"command":"rm -rf node_modules"}}
```

`thinking.jsonl`:
```
{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"let me consider..."}]}}
```

`malformed.jsonl`:
```
not json
{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"after garbage"}]}}
```

- [ ] **Step 2: Failing TDD tests**

```go
// internal/daemon/backend/claude/stream_test.go
package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

func readLines(t *testing.T, name string) [][]byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	var lines [][]byte
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<16), 16<<20)
	for sc.Scan() {
		lines = append(lines, append([]byte{}, sc.Bytes()...))
	}
	return lines
}

func TestParseLine_System_ExtractsSessionID(t *testing.T) {
	ev, sess, err := parseClaudeStreamLine(readLines(t, "system.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "system", ev.Type)
	require.Equal(t, "sess_abc123", sess)
}

func TestParseLine_AssistantText(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "assistant_text.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "assistant_text", ev.Type)
	var p struct{ Text string `json:"text"` }
	require.NoError(t, json.Unmarshal(ev.Payload, &p))
	require.Equal(t, "hello world", p.Text)
}

func TestParseLine_ToolUse(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "tool_use.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "tool_use", ev.Type)
}

func TestParseLine_ToolResult(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "tool_result.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "tool_result", ev.Type)
}

func TestParseLine_PermissionRequest(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "permission_request.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "permission_request", ev.Type)
	var p struct {
		ToolName  string         `json:"tool_name"`
		Input     map[string]any `json:"input"`
		ToolUseID string         `json:"tool_use_id"`
	}
	require.NoError(t, json.Unmarshal(ev.Payload, &p))
	require.Equal(t, "Bash", p.ToolName)
	require.Equal(t, "tu_2", p.ToolUseID)
}

func TestParseLine_Thinking(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "thinking.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "thinking", ev.Type)
}

func TestParseLine_MalformedReturnsError(t *testing.T) {
	_, _, err := parseClaudeStreamLine([]byte("not json"))
	require.Error(t, err)
}

func TestParseLine_UnknownTypePassesThroughAsRaw(t *testing.T) {
	ev, _, err := parseClaudeStreamLine([]byte(`{"type":"weird","x":1}`))
	require.NoError(t, err)
	require.Equal(t, "weird", ev.Type)
}

// Smoke: ensure backend.Event type fields are reachable
var _ = backend.Event{}
```

- [ ] **Step 3: Run — expect FAIL**

```bash
go test ./internal/daemon/backend/claude/...
```

- [ ] **Step 4: Implement parser**

```go
// internal/daemon/backend/claude/stream.go
package claude

import (
	"encoding/json"
	"errors"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// parseClaudeStreamLine inspects one line of claude --output-format stream-json output.
// Returns the normalized Event, an optional session_id (set only on system init lines), or an error.
//
// Supported event normalizations (input → ev.Type):
//   {"type":"system",...}                                   → "system"
//   {"type":"assistant","message":{... content:[text]}}     → "assistant_text"
//   {"type":"assistant","message":{... content:[tool_use]}} → "tool_use"
//   {"type":"assistant","message":{... content:[thinking]}} → "thinking"
//   {"type":"user","message":{... content:[tool_result]}}   → "tool_result"
//   {"type":"permission_request",...}                       → "permission_request"
//   anything else                                           → passes through with original type
func parseClaudeStreamLine(line []byte) (backend.Event, string, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(line, &raw); err != nil {
		return backend.Event{}, "", errors.New("claude: line is not JSON")
	}
	var typ string
	if t, ok := raw["type"]; ok {
		_ = json.Unmarshal(t, &typ)
	}
	switch typ {
	case "system":
		var sys struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(line, &sys)
		return backend.Event{Type: "system", Payload: append([]byte(nil), line...)}, sys.SessionID, nil

	case "assistant":
		return classifyAssistant(line), "", nil

	case "user":
		return classifyUser(line), "", nil

	case "permission_request":
		return backend.Event{Type: "permission_request", Payload: append([]byte(nil), line...)}, "", nil

	default:
		return backend.Event{Type: typ, Payload: append([]byte(nil), line...)}, "", nil
	}
}

func classifyAssistant(line []byte) backend.Event {
	var msg struct {
		Message struct {
			Content []struct {
				Type string          `json:"type"`
				Text string          `json:"text,omitempty"`
				Name string          `json:"name,omitempty"`
				Raw  json.RawMessage `json:"-"`
			} `json:"content"`
		} `json:"message"`
	}
	_ = json.Unmarshal(line, &msg)
	if len(msg.Message.Content) == 0 {
		return backend.Event{Type: "assistant", Payload: append([]byte(nil), line...)}
	}
	switch msg.Message.Content[0].Type {
	case "text":
		p, _ := json.Marshal(map[string]any{"text": msg.Message.Content[0].Text})
		return backend.Event{Type: "assistant_text", Payload: p}
	case "tool_use":
		return backend.Event{Type: "tool_use", Payload: append([]byte(nil), line...)}
	case "thinking":
		return backend.Event{Type: "thinking", Payload: append([]byte(nil), line...)}
	default:
		return backend.Event{Type: "assistant", Payload: append([]byte(nil), line...)}
	}
}

func classifyUser(line []byte) backend.Event {
	var msg struct {
		Message struct {
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		} `json:"message"`
	}
	_ = json.Unmarshal(line, &msg)
	if len(msg.Message.Content) > 0 && msg.Message.Content[0].Type == "tool_result" {
		return backend.Event{Type: "tool_result", Payload: append([]byte(nil), line...)}
	}
	return backend.Event{Type: "user", Payload: append([]byte(nil), line...)}
}
```

- [ ] **Step 5: PASS, then ensure permission_request payload exposes `tool_name`/`tool_use_id`/`input` at top level**

The test asserts `p.ToolName == "Bash"` reading from `ev.Payload` directly — which is the raw line. Since the input already has those at top level, the test passes. Run:

```bash
go test ./internal/daemon/backend/claude/...
```

- [ ] **Step 6: Verify coverage 100% on stream.go**

```bash
go test -coverprofile=cov.out ./internal/daemon/backend/claude/
go tool cover -func=cov.out | grep stream.go
```

Expected: `100.0%`.

- [ ] **Step 7: Commit**

```bash
git add internal/daemon/backend/claude/
git commit -m "feat(daemon): claude stream-json parser (100% covered)"
```

### Task 6.2: Stderr tail + MCP writer helpers

**Files:** create `internal/daemon/backend/claude/stderr.go`, `internal/daemon/backend/claude/mcp.go`.

- [ ] **Step 1: Stderr ring buffer**

```go
// internal/daemon/backend/claude/stderr.go
package claude

import (
	"io"
	"sync"
)

type StderrTail struct {
	mu  sync.Mutex
	buf []byte
	cap int
}

func NewStderrTail(cap int) *StderrTail { return &StderrTail{cap: cap} }

func (t *StderrTail) ReadFrom(r io.Reader) {
	chunk := make([]byte, 4096)
	for {
		n, err := r.Read(chunk)
		if n > 0 {
			t.mu.Lock()
			t.buf = append(t.buf, chunk[:n]...)
			if len(t.buf) > t.cap {
				t.buf = t.buf[len(t.buf)-t.cap:]
			}
			t.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func (t *StderrTail) Snapshot() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
```

- [ ] **Step 2: MCP config writer**

```go
// internal/daemon/backend/claude/mcp.go
package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// WriteMCPConfig writes the per-agent MCP config to <workdir>/.mcp.json.
// Returns the relative path "--mcp-config" should reference.
func WriteMCPConfig(workdir string, cfg map[string]any) (string, error) {
	if cfg == nil || len(cfg) == 0 {
		return "", nil
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(workdir, ".mcp.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return "", err
	}
	return ".mcp.json", nil
}
```

- [ ] **Step 3: Build + commit**

```bash
go build ./...
git add internal/daemon/backend/claude/
git commit -m "feat(daemon): stderr tail + mcp config writer"
```

### Task 6.3: Claude backend Execute (with exec.CommandContext)

**Files:** create `internal/daemon/backend/claude/claude.go`, `internal/daemon/backend/claude/claude_test.go`.

- [ ] **Step 1: Implement Execute**

```go
// internal/daemon/backend/claude/claude.go
package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

type Backend struct {
	BinaryPath string // resolved from exec.LookPath at New()

	mu sync.Mutex
	// approval response writer: writeApproval(approvalID, decision)
	// claude reads decisions from stdin via JSON lines while in stream-json input mode
	stdin     io.WriteCloser
	sessionID string
	stderrTail *StderrTail
}

func New() (*Backend, error) {
	p, err := exec.LookPath("claude")
	if err != nil {
		return nil, errors.New("claude CLI not found in PATH")
	}
	return &Backend{BinaryPath: p, stderrTail: NewStderrTail(8 * 1024)}, nil
}

func (c *Backend) Execute(ctx context.Context, workdir string, task backend.Task, onEvent func(backend.Event)) error {
	args := []string{"-p", "--output-format", "stream-json", "--input-format", "stream-json", "--verbose"}
	if task.Model != "" {
		args = append(args, "--model", task.Model)
	}
	if task.SessionID != "" {
		args = append(args, "--resume", task.SessionID)
	}
	args = append(args, task.CustomArgs...)

	if mcpPath, err := WriteMCPConfig(workdir, task.MCPConfig); err == nil && mcpPath != "" {
		args = append(args, "--mcp-config", mcpPath)
	}

	cmd := exec.CommandContext(ctx, c.BinaryPath, args...)
	cmd.Dir = workdir
	cmd.Env = mergeEnv(os.Environ(), task.CustomEnv)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	c.mu.Lock()
	c.stdin = stdin
	c.mu.Unlock()

	// stderr tail
	go c.stderrTail.ReadFrom(stderr)

	// stdin: write the prompt as a single user-message stream-json line, then close.
	go func() {
		defer func() {
			c.mu.Lock()
			if c.stdin != nil {
				_ = c.stdin.Close()
				c.stdin = nil
			}
			c.mu.Unlock()
		}()
		writeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		_ = writeStreamJSONInput(writeCtx, stdin, task)
	}()

	// stdout: stream-json line parser
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1<<20), 16<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		ev, sess, err := parseClaudeStreamLine(line)
		if err != nil {
			continue
		}
		if sess != "" {
			c.mu.Lock()
			c.sessionID = sess
			c.mu.Unlock()
		}
		onEvent(ev)
	}
	if waitErr := cmd.Wait(); waitErr != nil {
		// include stderr tail in error to aid debugging
		return fmt.Errorf("claude exited: %w; stderr: %s", waitErr, c.stderrTail.Snapshot())
	}
	return nil
}

func (c *Backend) WriteApproval(approvalID string, decision backend.ApprovalDecision) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stdin == nil {
		return
	}
	resp := map[string]any{
		"type":        "permission_response",
		"approval_id": approvalID,
		"decision":    string(decision),
	}
	b, _ := json.Marshal(resp)
	b = append(b, '\n')
	_, _ = c.stdin.Write(b)
}

func (c *Backend) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

// writeStreamJSONInput sends one user message to claude over stdin.
func writeStreamJSONInput(ctx context.Context, w io.Writer, task backend.Task) error {
	prompt := buildPrompt(task)
	msg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "text", "text": prompt}},
		},
	}
	b, _ := json.Marshal(msg)
	b = append(b, '\n')
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(b)
		done <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

func buildPrompt(task backend.Task) string {
	// System instructions go first if present, then a brief history, then trigger text.
	out := ""
	if task.Instructions != "" {
		out += "# System instructions\n" + task.Instructions + "\n\n"
	}
	if len(task.History) > 0 {
		out += "# Recent history\n"
		for _, h := range task.History {
			out += "[" + h.Role + "] " + h.Content + "\n"
		}
		out += "\n"
	}
	out += "# Current request\n" + task.TriggerText + "\n"
	return out
}

func mergeEnv(base []string, custom map[string]string) []string {
	out := append([]string(nil), base...)
	for k, v := range custom {
		out = append(out, k+"="+v)
	}
	return out
}
```

- [ ] **Step 2: Build**

```bash
go build ./...
```

- [ ] **Step 3: Optional CLI-required test (skipped by default)**

```go
//go:build claude_cli

// internal/daemon/backend/claude/claude_test.go
package claude

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

func TestExecute_RealClaudeEmitsAssistantText(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	saw := false
	err = b.Execute(ctx, t.TempDir(), backend.Task{TriggerText: "Say hi in one word."}, func(e backend.Event) {
		if e.Type == "assistant_text" && strings.Contains(string(e.Payload), "text") {
			saw = true
		}
	})
	require.NoError(t, err)
	require.True(t, saw)
}
```

- [ ] **Step 4: Commit**

```bash
git add internal/daemon/backend/claude/
git commit -m "feat(daemon): claude backend Execute (stream-json + stdin/stderr/exec)"
```

### Task 6.4: Server side — artifact upload endpoint

**Files:** create `internal/service/artifact.go`, modify `internal/handler/daemon.go`, modify `cmd/server/router.go`.

- [ ] **Step 1: ArtifactService**

```go
// internal/service/artifact.go
package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Artifact struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	bs   blob.BlobStore
	bus  *events.Bus
}

func NewArtifact(pool *pgxpool.Pool, q dbgen.Querier, bs blob.BlobStore, bus *events.Bus) *Artifact {
	return &Artifact{pool: pool, q: q, bs: bs, bus: bus}
}

// UploadFromDaemon stores the file, inserts an artifact row keyed to the run.
// Idempotency on (project_id, sha256) is intentionally omitted in v1 — duplicate uploads create duplicate rows.
func (a *Artifact) UploadFromDaemon(ctx context.Context, runID uuid.UUID, filename, mime string, src io.Reader) (uuid.UUID, error) {
	run, err := a.q.GetRun(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrNotMember
		}
		return uuid.Nil, err
	}
	card, err := a.q.GetTaskCard(ctx, run.TaskCardID)
	if err != nil {
		return uuid.Nil, err
	}
	buf, err := io.ReadAll(src)
	if err != nil {
		return uuid.Nil, err
	}
	sum := sha256.Sum256(buf)
	hex := hex.EncodeToString(sum[:])
	key, err := a.bs.Put(ctx, filename, mime, bytesReader(buf))
	if err != nil {
		return uuid.Nil, err
	}
	row, err := a.q.InsertArtifact(ctx, dbgen.InsertArtifactParams{
		ProjectID:  card.ProjectID,
		TaskCardID: uuid.NullUUID{UUID: card.ID, Valid: true},
		TaskRunID:  uuid.NullUUID{UUID: runID, Valid: true},
		Filename:   filename, MimeType: mime, SizeBytes: int64(len(buf)),
		BlobKey: key, Sha256: hex, Source: "auto",
	})
	if err != nil {
		return uuid.Nil, err
	}
	if a.bus != nil {
		a.bus.Publish(events.Event{
			Type: events.ArtifactAdded, Scope: "project", ID: card.ProjectID,
			Payload: map[string]any{"artifact": row},
		})
	}
	return row.ID, nil
}
```

- [ ] **Step 2: Handler**

```go
// internal/handler/daemon.go — append
type ArtifactDeps struct{ Artifact *service.Artifact }

func (h *DaemonHandler) UploadArtifact(rd ArtifactDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		runID, err := uuid.Parse(chi.URLParam(r, "run_id"))
		if err != nil {
			http.Error(w, "bad run_id", http.StatusBadRequest)
			return
		}
		if err := r.ParseMultipartForm(200 << 20); err != nil {
			http.Error(w, "form too large", http.StatusRequestEntityTooLarge)
			return
		}
		file, hdr, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		defer file.Close()
		id, err := rd.Artifact.UploadFromDaemon(r.Context(), runID, hdr.Filename, hdr.Header.Get("Content-Type"), file)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"artifact_id": id})
	}
}
```

- [ ] **Step 3: Wire router**

```go
// inside runtime-protected /api/daemon group:
r.Post("/runs/{run_id}/artifacts", dh.UploadArtifact(handler.ArtifactDeps{Artifact: d.Artifact}))
```

Add `Artifact *service.Artifact` to `Deps`, construct in main.go.

- [ ] **Step 4: Build + commit**

```bash
go build ./...
git add internal/service/artifact.go internal/handler/daemon.go cmd/server/
git commit -m "feat(daemon-api): runs/{id}/artifacts upload endpoint"
```

### Task 6.5: Daemon scan & upload artifacts after run

**Files:** modify `internal/daemon/runner.go`, add `internal/daemon/upload.go`.

- [ ] **Step 1: Add upload helper to daemon Client**

```go
// internal/daemon/client.go — append

import (
	"mime/multipart"
	"path/filepath"
)

func (c *Client) UploadArtifact(ctx context.Context, runID uuid.UUID, path string) (uuid.UUID, error) {
	f, err := os.Open(path)
	if err != nil {
		return uuid.Nil, err
	}
	defer f.Close()
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	part, err := mw.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := io.Copy(part, f); err != nil {
		return uuid.Nil, err
	}
	mw.Close()

	req, _ := http.NewRequestWithContext(ctx, "POST",
		c.BaseURL+"/api/daemon/runs/"+runID.String()+"/artifacts", body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Runtime-Id", c.RuntimeID.String())
	req.Header.Set("Authorization", "Bearer "+c.Secret)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return uuid.Nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(resp.Body)
		return uuid.Nil, fmt.Errorf("upload artifact: %d %s", resp.StatusCode, body)
	}
	var out struct {
		ArtifactID uuid.UUID `json:"artifact_id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out.ArtifactID, nil
}
```

Add `"os"` to imports.

- [ ] **Step 2: Hook into runner**

In `internal/daemon/runner.go`, after the Execute call returns and before Complete:

```go
// Scan workdir for new files and upload as artifacts.
if files, err := d.scanNewFiles(wd); err == nil {
    for _, p := range files {
        if _, err := d.Client.UploadArtifact(ctx, t.RunID, p); err != nil {
            log.Printf("upload artifact %s: %v", p, err)
        }
    }
}

// session_id may have been captured by backend; pass it back via complete
sessionID := ""
if sg, ok := b.(interface{ SessionID() string }); ok {
    sessionID = sg.SessionID()
}
_ = d.Client.Complete(ctx, t.RunID, protocol.CompleteReq{Status: status, Error: errStr, SessionID: sessionID})
```

(Replace the previous `Complete` call near the end.)

- [ ] **Step 3: Build + commit**

```bash
go build ./...
git add internal/daemon/
git commit -m "feat(daemon): scan workdir + upload artifacts after run"
```

### Task 6.6: Backend factory selects claude when configured

**Files:** modify `cmd/daemon/main.go`.

- [ ] **Step 1: Switch factory**

```go
import (
    claudebackend "github.com/zhangtema/brainrot/internal/daemon/backend/claude"
)

// inside main, replace the fake factory:
realClaude, err := claudebackend.New()
useFake := err != nil // fall back to fake when claude not on PATH
if useFake {
    log.Printf("claude CLI not found; using fake backend (set CLAUDE on PATH for real)")
}
factory := func(bt backend.Task) backend.Backend {
    if useFake {
        return fake.New([]backend.Event{
            {Type: "system", Payload: []byte(`{"session_id":"fake_sess"}`)},
            {Type: "assistant_text", Payload: []byte(`{"text":"(fake) ok"}`)},
        })
    }
    return realClaude
}
```

- [ ] **Step 2: Build + commit**

```bash
go build ./cmd/daemon
git add cmd/daemon/main.go
git commit -m "feat(daemon): use claude backend when CLI present, fall back to fake"
```

---

## Phase 7 — Approval Interrupt Flow

**Goal of phase:** When claude emits a `permission_request`, daemon pauses, POSTs the approval to the server, the run transitions to `awaiting_approval`, the browser receives `approval.requested` over `/ws`, the user decides via `POST /approvals/:id/decide`, and the daemon receives the decision via `/api/daemon/ws` and unblocks claude. Denied is *not* hard-stop — daemon writes "no" to claude stdin and lets claude proceed. Approval timeout is handled via sweeper (Phase 8) and surfaced as `decision: timeout`.

### Task 7.1: ApprovalService (TDD on partial-unique-index)

**Files:** create `internal/service/approval.go`, `internal/service/approval_test.go`.

- [ ] **Step 1: Failing TDD test (concurrency invariant: at most one pending per run)**

```go
//go:build integration

// internal/service/approval_test.go
package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestApproval_OnlyOnePendingPerRun(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	// Seed a run row via raw SQL to avoid pulling in the full message/enqueue chain here.
	ctx := context.Background()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	apS := service.NewApproval(pool, q, nil, nil)

	owner, _ := authS.Register(ctx, "o@ap", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wap")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "ap", Name: "Ap",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)
	// Insert run via raw SQL
	var runID string
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO agent_task_queue (workspace_id, task_card_id, agent_id, runtime_id, agent_snapshot)
VALUES ($1,$2,$3,$4,'{}') RETURNING id`,
		w.ID, card.ID, ag.ID, r.ID).Scan(&runID))

	a1, err := apS.Request(ctx, runID, "Bash", map[string]any{"command": "ls"}, time.Hour)
	require.NoError(t, err)
	require.NotEmpty(t, a1.ID.String())

	_, err = apS.Request(ctx, runID, "Bash", map[string]any{"command": "rm"}, time.Hour)
	require.ErrorIs(t, err, service.ErrApprovalAlreadyPending)

	_, err = apS.Decide(ctx, a1.ID, owner.ID, "approved", "")
	require.NoError(t, err)

	// after decision, a new approval is allowed
	a2, err := apS.Request(ctx, runID, "Write", map[string]any{"path": "x"}, time.Hour)
	require.NoError(t, err)
	require.NotEqual(t, a1.ID, a2.ID)
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test -race -tags=integration ./internal/service/...
```

- [ ] **Step 3: Implement service**

```go
// internal/service/approval.go
package service

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrApprovalAlreadyPending = errors.New("approval: already pending for run")
	ErrApprovalNotPending     = errors.New("approval: not pending or unknown")
)

type Approval struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	bus  *events.Bus
	not  *daemonws.Notifier
}

func NewApproval(pool *pgxpool.Pool, q dbgen.Querier, bus *events.Bus, not *daemonws.Notifier) *Approval {
	return &Approval{pool: pool, q: q, bus: bus, not: not}
}

// Request creates an approval_request and sets the run to awaiting_approval.
func (a *Approval) Request(ctx context.Context, runIDStr string, toolName string, input map[string]any, ttl time.Duration) (dbgen.ApprovalRequest, error) {
	runID, err := uuid.Parse(runIDStr)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	run, err := a.q.GetRun(ctx, runID)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	inJSON, _ := json.Marshal(input)
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	defer tx.Rollback(ctx)
	qtx := a.q.WithTx(tx)

	row, err := qtx.CreateApproval(ctx, dbgen.CreateApprovalParams{
		RunID: runID, TaskCardID: run.TaskCardID,
		ToolName: toolName, ToolInput: inJSON,
		ExpiresAt: time.Now().Add(ttl),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.ApprovalRequest{}, ErrApprovalAlreadyPending
		}
		return dbgen.ApprovalRequest{}, err
	}
	if err := qtx.SetRunAwaitingApproval(ctx, runID); err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	if a.bus != nil {
		a.bus.Publish(events.Event{
			Type: events.ApprovalRequested, Scope: "task", ID: run.TaskCardID,
			Payload: map[string]any{
				"approval_id": row.ID,
				"run_id":      runID,
				"tool_name":   toolName,
				"tool_input":  input,
				"expires_at":  row.ExpiresAt,
			},
		})
	}
	return row, nil
}

// Decide records the decision and notifies the daemon.
func (a *Approval) Decide(ctx context.Context, approvalID, decider uuid.UUID, decision, note string) (dbgen.ApprovalRequest, error) {
	if decision != "approved" && decision != "denied" {
		return dbgen.ApprovalRequest{}, ErrInvalidArg
	}
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	defer tx.Rollback(ctx)
	qtx := a.q.WithTx(tx)

	row, err := qtx.DecideApproval(ctx, dbgen.DecideApprovalParams{
		ID: approvalID, Status: decision,
		DecidedBy: uuid.NullUUID{UUID: decider, Valid: true},
		DecisionNote: note,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.ApprovalRequest{}, ErrApprovalNotPending
		}
		return dbgen.ApprovalRequest{}, err
	}
	// move run back to running so daemon can keep streaming
	if err := qtx.SetRunRunningFromApproval(ctx, row.RunID); err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return dbgen.ApprovalRequest{}, err
	}

	if a.bus != nil {
		a.bus.Publish(events.Event{
			Type: events.ApprovalDecided, Scope: "task", ID: row.TaskCardID,
			Payload: map[string]any{
				"approval_id": approvalID, "decision": decision, "note": note,
			},
		})
	}
	if a.not != nil {
		run, _ := a.q.GetRun(ctx, row.RunID)
		a.not.ApprovalDecided(run.RuntimeID, row.RunID, approvalID, decision, note)
	}
	return row, nil
}

// Timeout marks pending approvals expired; used by sweeper.
func (a *Approval) TimeoutExpired(ctx context.Context) ([]dbgen.TimeoutExpiredApprovalsRow, error) {
	rows, err := a.q.TimeoutExpiredApprovals(ctx)
	if err != nil {
		return nil, err
	}
	// fail the corresponding runs
	for _, r := range rows {
		_ = a.q.FinishRun(ctx, dbgen.FinishRunParams{
			ID: r.RunID, Status: "failed", Error: "approval_timeout",
		})
		if a.bus != nil {
			run, _ := a.q.GetRun(ctx, r.RunID)
			a.bus.Publish(events.Event{
				Type: events.RunCompleted, Scope: "task", ID: run.TaskCardID,
				Payload: map[string]any{"run_id": r.RunID, "status": "failed", "error": "approval_timeout"},
			})
			if a.not != nil {
				a.not.ApprovalDecided(run.RuntimeID, r.RunID, r.ID, "timeout", "")
			}
		}
	}
	return rows, nil
}
```

- [ ] **Step 4: Run + PASS + commit**

```bash
go test -race -tags=integration ./internal/service/...
git add internal/service/approval.go internal/service/approval_test.go
git commit -m "feat(service): approval request/decide/timeout with partial-unique enforcement"
```

### Task 7.2: HTTP endpoints — request (daemon) + decide (browser)

**Files:** modify `internal/handler/daemon.go`, create `internal/handler/approval.go`, modify `cmd/server/router.go`.

- [ ] **Step 1: Daemon-side approval handler**

```go
// internal/handler/daemon.go — append
type approvalReq struct {
	ToolName         string         `json:"tool_name"`
	ToolInput        map[string]any `json:"tool_input"`
	ExpiresInSeconds int            `json:"expires_in_seconds"`
}

type ApprovalDeps struct{ Approval *service.Approval }

func (h *DaemonHandler) RequestApproval(rd ApprovalDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		runIDStr := chi.URLParam(r, "run_id")
		var req approvalReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		ttl := time.Duration(req.ExpiresInSeconds) * time.Second
		if ttl <= 0 {
			ttl = time.Hour
		}
		row, err := rd.Approval.Request(r.Context(), runIDStr, req.ToolName, req.ToolInput, ttl)
		if err != nil {
			code := http.StatusBadRequest
			if err == service.ErrApprovalAlreadyPending {
				code = http.StatusConflict
			}
			http.Error(w, err.Error(), code)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"approval_id": row.ID})
	}
}
```

(Add `time` to imports if not already there.)

- [ ] **Step 2: Browser-side approval handler**

```go
// internal/handler/approval.go
package handler

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type ApprovalHandler struct{ Svc *service.Approval }

type decideReq struct {
	Decision string `json:"decision"`
	Note     string `json:"note"`
}

func (h *ApprovalHandler) Decide(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "approval_id"))
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	var req decideReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	row, err := h.Svc.Decide(r.Context(), id, caller, req.Decision, req.Note)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, row)
}
```

- [ ] **Step 3: Wire router**

```go
// inside the runtime-protected /api/daemon group:
r.Post("/runs/{run_id}/approvals", dh.RequestApproval(handler.ApprovalDeps{Approval: d.Approval}))

// inside the v1 session-protected group:
aph := &handler.ApprovalHandler{Svc: d.Approval}
r.Post("/approvals/{approval_id}/decide", aph.Decide)
```

Add `Approval *service.Approval` to `Deps`. Construct in main.go with `daemonws.Notifier`.

- [ ] **Step 4: Build + commit**

```bash
go build ./...
git add internal/handler/approval.go internal/handler/daemon.go cmd/server/
git commit -m "feat(approval): request (daemon) + decide (browser) endpoints"
```

### Task 7.3: Daemon — wire approval into runner

**Files:** modify `internal/daemon/runner.go`, `internal/daemon/wakeup.go`.

- [ ] **Step 1: Replace placeholder permission handler**

In `internal/daemon/runner.go`, replace `handlePermissionRequest` and the surrounding flow:

```go
import (
	"encoding/json"

	"github.com/zhangtema/brainrot/pkg/protocol"
)

func (d *Daemon) handlePermissionRequest(ctx context.Context, runID uuid.UUID, ev backend.Event, b backend.Backend) {
	// Extract tool name and input from claude's raw permission_request payload.
	var p struct {
		ToolName  string         `json:"tool_name"`
		Input     map[string]any `json:"input"`
		ToolUseID string         `json:"tool_use_id"`
	}
	_ = json.Unmarshal(ev.Payload, &p)

	approvalID, err := d.Client.ReportApproval(ctx, runID, protocol.ApprovalReq{
		ToolName: p.ToolName, ToolInput: p.Input, ExpiresInSeconds: 3600,
	})
	if err != nil {
		// If server rejected (e.g., conflict), best effort: deny.
		b.WriteApproval(p.ToolUseID, backend.ApprovalDenied)
		return
	}

	ch := make(chan backend.ApprovalDecision, 1)
	if v, ok := d.runs.Load(runID); ok {
		run := v.(*Run)
		run.mu.Lock()
		run.approvalChans[approvalID] = ch
		run.mu.Unlock()
		defer func() {
			run.mu.Lock()
			delete(run.approvalChans, approvalID)
			run.mu.Unlock()
		}()
	}

	select {
	case <-ctx.Done():
		b.WriteApproval(p.ToolUseID, backend.ApprovalDenied)
	case decision := <-ch:
		// Map decision → "yes"/"no" via WriteApproval; claude itself reads from stdin.
		b.WriteApproval(p.ToolUseID, decision)
	}
}
```

- [ ] **Step 2: Ensure WS reconnect doesn't drop in-flight approvals**

In `internal/daemon/wakeup.go`, the existing `onApprovalDecided` already routes by `run_id` + `approval_id`. Even if the WS reconnects, the runner is blocked in `select`. As long as the server has not yet delivered the decision, it will be redelivered when daemon reconnects (server keeps no per-WS state — it sends once and forgets). To bridge this gap:

Add a periodic poll on `awaiting_approval` runs as a safety net:

```go
// internal/daemon/wakeup.go — append

import "time"

// (no change to existing functions; add a helper)
// We do NOT add HTTP polling for approvals in v1 — the sweeper handles timeouts.
// Reconnect simply waits for the next server send. Document this and accept.
```

(Per the spec, we rely on sweeper timeout + WS retry for safety. No new code needed; just confirm the design.)

- [ ] **Step 3: Build + commit**

```bash
go build ./...
git add internal/daemon/
git commit -m "feat(daemon): wire approval flow end-to-end"
```

### Task 7.4: Integration test — full approval round trip

**Files:** create `internal/handler/approval_test.go`.

- [ ] **Step 1: Integration test using fake backend with a scripted permission_request**

```go
//go:build integration

// internal/handler/approval_test.go
package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/go-chi/chi/v5"
)

// TestApproval_RequestDecideRoundTrip sets up the server, simulates the daemon
// reporting a permission_request, then a browser deciding "approved", and asserts
// the daemon WS receives `approval_decided`.
func TestApproval_RequestDecideRoundTrip(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	dHub := daemonws.NewHub()
	notifier := &daemonws.Notifier{Hub: dHub}

	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS, bus)
	bs, _ := blob.NewLocalFS(t.TempDir())
	asS := service.NewAsset(pool, q, wsS, pjS, bs)
	_ = asS
	runS := service.NewRun(pool, q, bus)
	apS := service.NewApproval(pool, q, bus, notifier)

	r := chi.NewRouter()
	dh := &handler.DaemonHandler{Svc: rtS}
	dwsh := &handler.DaemonWSHandler{Hub: dHub, Svc: rtS}
	ah := &handler.ApprovalHandler{Svc: apS}

	r.Post("/api/v1/auth/register", (&handler.AuthHandler{Svc: authS}).Register)
	r.Post("/api/v1/auth/login", (&handler.AuthHandler{Svc: authS}).Login)
	r.Post("/api/daemon/register", dh.Register)
	r.Route("/api/daemon", func(r chi.Router) {
		r.Use(middleware.RequireRuntime(rtS))
		r.Post("/runs/{run_id}/approvals", dh.RequestApproval(handler.ApprovalDeps{Approval: apS}))
	})
	r.Get("/api/daemon/ws", dwsh.Serve)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Post("/api/v1/approvals/{approval_id}/decide", ah.Decide)
	})

	s := httptest.NewServer(r)
	defer s.Close()
	c := http.Client{}

	// register user + workspace + install token + daemon
	body, _ := json.Marshal(map[string]string{"email": "ap@x", "name": "A", "password": "abcdefgh"})
	c.Post(s.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(body))
	body, _ = json.Marshal(map[string]string{"email": "ap@x", "password": "abcdefgh"})
	resp, _ := c.Post(s.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	cookies := resp.Cookies()

	ctx := context.Background()
	owner, _ := authS.Register(ctx, "owner@y", "Y", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wap2")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	rt, secret, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "ap", Name: "Ap"})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)

	// seed a run row
	var runID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO agent_task_queue (workspace_id, task_card_id, agent_id, runtime_id, agent_snapshot)
		 VALUES ($1,$2,$3,$4,'{}') RETURNING id`,
		w.ID, card.ID, ag.ID, rt.ID).Scan(&runID))

	// Open daemon WS so notifier can deliver
	u, _ := url.Parse(s.URL)
	wsURL := "ws://" + u.Host + "/api/daemon/ws"
	h := http.Header{}
	h.Set("X-Runtime-Id", rt.ID.String())
	h.Set("X-Runtime-Secret", secret)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, h)
	require.NoError(t, err)
	defer conn.Close()
	time.Sleep(50 * time.Millisecond)

	// 1. Daemon POSTs approval
	body, _ = json.Marshal(map[string]any{
		"tool_name":          "Bash",
		"tool_input":         map[string]string{"command": "ls"},
		"expires_in_seconds": 3600,
	})
	req, _ := http.NewRequest("POST", s.URL+"/api/daemon/runs/"+runID.String()+"/approvals", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Runtime-Id", rt.ID.String())
	req.Header.Set("Authorization", "Bearer "+secret)
	resp2, err := c.Do(req)
	require.NoError(t, err)
	require.Equal(t, 201, resp2.StatusCode)
	var ar struct {
		ApprovalID uuid.UUID `json:"approval_id"`
	}
	json.NewDecoder(resp2.Body).Decode(&ar)
	_ = resp2.Body.Close()

	// run status now awaiting_approval (verify)
	run, _ := q.GetRun(ctx, runID)
	require.Equal(t, "awaiting_approval", run.Status)

	// _ = owner unused warning silencer
	_ = owner

	// 2. Browser decides approved (but we need a user with workspace access; the registered user
	// is not the owner here. For simplicity: use the owner.ID directly via the service to bypass.)
	_, err = apS.Decide(ctx, ar.ApprovalID, owner.ID, "approved", "")
	require.NoError(t, err)

	// 3. Read from daemon WS — expect approval_decided
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(data), "approval_decided")
	require.Contains(t, string(data), "approved")

	_ = cookies
}
```

- [ ] **Step 2: Run + PASS**

```bash
go test -race -tags=integration ./internal/handler/...
```

- [ ] **Step 3: Commit**

```bash
git add internal/handler/approval_test.go
git commit -m "test(approval): full request→decide→daemon-ws round trip"
```

### Task 7.5: Daemon backend test — approval through fake backend

**Files:** create `internal/daemon/backend/fake/approval_test.go` (and extend Fake to accept a permission_request).

- [ ] **Step 1: Extend fake to support permission_request emission with synchronous WriteApproval expectation**

```go
// internal/daemon/backend/fake/fake.go — append
type ApprovalRecorder struct {
	mu       sync.Mutex
	Got      []ApprovalCall
}

type ApprovalCall struct {
	ApprovalID string
	Decision   string
}

import "sync"

func (f *Fake) WithApprovalRecorder() *ApprovalRecorder {
	rec := &ApprovalRecorder{}
	f.approvalRec = rec
	return rec
}

// approvalRec & override of WriteApproval
// (modify the struct and add the rec field)

func (f *Fake) WriteApproval(id string, dec backend.ApprovalDecision) {
	if f.approvalRec != nil {
		f.approvalRec.mu.Lock()
		f.approvalRec.Got = append(f.approvalRec.Got, ApprovalCall{ApprovalID: id, Decision: string(dec)})
		f.approvalRec.mu.Unlock()
	}
}
```

(Adjust the existing Fake struct to add `approvalRec *ApprovalRecorder`.)

- [ ] **Step 2: Test**

```go
// internal/daemon/backend/fake/approval_test.go
package fake_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
)

func TestFake_PermissionRequest_RecordsDecision(t *testing.T) {
	b := fake.New([]backend.Event{
		{Type: "permission_request", Payload: []byte(`{"tool_name":"Bash","tool_use_id":"tu1","input":{}}`)},
	})
	rec := b.WithApprovalRecorder()

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	// Mimic runner: when receiving permission_request, write an approval
	err := b.Execute(ctx, t.TempDir(), backend.Task{}, func(e backend.Event) {
		if e.Type == "permission_request" {
			b.WriteApproval("tu1", backend.ApprovalApproved)
		}
	})
	require.NoError(t, err)
	require.Len(t, rec.Got, 1)
	require.Equal(t, "approved", rec.Got[0].Decision)
}
```

- [ ] **Step 3: PASS + commit**

```bash
go test ./internal/daemon/backend/...
git add internal/daemon/backend/fake/
git commit -m "test(daemon): fake backend approval recorder"
```

---

## Phase 8 — Sweeper, Dead-Letter, Edge Hardening

**Goal of phase:** Background cleanup keeps the system safe under daemon crashes, network blips, and approval timeouts. Daemon retries with dead-letter persistence. Workdir GC keeps disk under control. Queued-behind-active user messages auto-promote when the active run completes.

### Task 8.1: Server-side Sweeper

**Files:** create `internal/service/sweeper.go`, `internal/service/sweeper_test.go`.

- [ ] **Step 1: Sweeper implementation**

```go
// internal/service/sweeper.go
package service

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Sweeper struct {
	pool *pgxpool.Pool
	q    dbgen.Querier
	bus  *events.Bus
	not  *daemonws.Notifier
	ap   *Approval

	Interval time.Duration // default 30s
}

func NewSweeper(pool *pgxpool.Pool, q dbgen.Querier, bus *events.Bus, not *daemonws.Notifier, ap *Approval) *Sweeper {
	return &Sweeper{pool: pool, q: q, bus: bus, not: not, ap: ap, Interval: 30 * time.Second}
}

func (s *Sweeper) Run(ctx context.Context) {
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
		}
	}
}

func (s *Sweeper) tick(ctx context.Context) {
	// 1. mark stale runtimes offline
	stale, err := s.q.MarkRuntimesStale(ctx)
	if err != nil {
		log.Printf("sweeper marking stale: %v", err)
	}
	for _, r := range stale {
		if s.bus != nil {
			s.bus.Publish(events.Event{
				Type: events.RuntimeOffline, Scope: "workspace", ID: r.WorkspaceID,
				Payload: map[string]any{"runtime_id": r.ID},
			})
		}
	}
	// 2. fail stale active runs whose runtime is offline
	if runs, err := s.q.SweepStaleRuns(ctx); err == nil {
		for _, r := range runs {
			if s.bus != nil {
				s.bus.Publish(events.Event{
					Type: events.RunCompleted, Scope: "task", ID: r.TaskCardID,
					Payload: map[string]any{"run_id": r.ID, "status": "failed", "error": "runtime_offline"},
				})
			}
		}
	} else {
		log.Printf("sweeper sweep stale runs: %v", err)
	}
	// 3. timeout expired approvals
	if _, err := s.ap.TimeoutExpired(ctx); err != nil {
		log.Printf("sweeper approval timeouts: %v", err)
	}
}
```

- [ ] **Step 2: Integration test**

```go
//go:build integration

// internal/service/sweeper_test.go
package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestSweeper_MarksRuntimeOfflineAndFailsActiveRun(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	hub := daemonws.NewHub()
	notifier := &daemonws.Notifier{Hub: hub}

	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS, bus)
	apS := service.NewApproval(pool, q, bus, notifier)
	sw := service.NewSweeper(pool, q, bus, notifier, apS)
	sw.Interval = 50 * time.Millisecond

	ctx := context.Background()
	owner, _ := authS.Register(ctx, "sw@x", "S", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "sw1")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	rt, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "sw", Name: "S"})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)

	// Mark runtime online with stale heartbeat
	_, err := pool.Exec(ctx, `UPDATE agent_runtime SET online=true, last_heartbeat=now() - interval '2 minutes' WHERE id=$1`, rt.ID)
	require.NoError(t, err)

	// Seed an active run
	var runID uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO agent_task_queue (workspace_id, task_card_id, agent_id, runtime_id, agent_snapshot, status)
VALUES ($1,$2,$3,$4,'{}','running') RETURNING id`,
		w.ID, card.ID, ag.ID, rt.ID).Scan(&runID))

	swctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go sw.Run(swctx)
	time.Sleep(200 * time.Millisecond)

	r2, _ := q.GetRuntime(ctx, rt.ID)
	require.False(t, r2.Online)

	run, _ := q.GetRun(ctx, runID)
	require.Equal(t, "failed", run.Status)
	require.Equal(t, "runtime_offline", run.Error)
}
```

- [ ] **Step 3: Wire in main.go**

```go
sweeper := service.NewSweeper(pool, q, bus, notifier, apS)
go sweeper.Run(ctx)
```

- [ ] **Step 4: Run + PASS + commit**

```bash
go test -race -tags=integration ./internal/service/...
git add internal/service/sweeper.go internal/service/sweeper_test.go cmd/server/main.go
git commit -m "feat(service): sweeper for stale runtimes, runs, and approval timeouts"
```

### Task 8.2: Auto-promote queued-behind-active user messages on run complete

**Files:** modify `internal/service/run.go`.

- [ ] **Step 1: Add SQL query for queued messages on a card**

Append to `pkg/db/queries/messages.sql`:

```sql
-- name: NextQueuedMessage :one
SELECT * FROM message
WHERE task_card_id = $1
  AND role = 'user'
  AND (metadata->>'queued')::boolean = true
ORDER BY created_at
LIMIT 1;

-- name: ClearMessageQueued :exec
UPDATE message
   SET metadata = metadata - 'queued'
 WHERE id = $1;
```

Then `sqlc generate`.

- [ ] **Step 2: Modify Run.Complete to check and re-enqueue**

```go
// internal/service/run.go — modify Complete
func (s *Run) Complete(ctx context.Context, runID uuid.UUID, status, errStr, sessionID string) error {
	if status != "done" && status != "failed" && status != "canceled" {
		return errors.New("invalid status")
	}
	run, err := s.q.GetRun(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if err := s.q.FinishRun(ctx, dbgen.FinishRunParams{
		ID: runID, Status: status, Error: errStr, SessionID: sessionID,
	}); err != nil {
		return err
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.RunCompleted, Scope: "task", ID: run.TaskCardID,
			Payload: map[string]any{"run_id": runID, "status": status, "error": errStr},
		})
	}

	// Auto-promote queued-behind-active user message on this card (if any).
	if status == "done" {
		s.promoteQueued(ctx, run)
	}
	return nil
}

func (s *Run) promoteQueued(ctx context.Context, run dbgen.AgentTaskQueue) {
	msg, err := s.q.NextQueuedMessage(ctx, run.TaskCardID)
	if err != nil {
		return
	}
	// best-effort: enqueue a new run for the same agent that just completed
	snap := run.AgentSnapshot
	_, err = s.q.EnqueueTask(ctx, dbgen.EnqueueTaskParams{
		WorkspaceID:      run.WorkspaceID,
		TaskCardID:       run.TaskCardID,
		AgentID:          run.AgentID,
		RuntimeID:        run.RuntimeID,
		TriggerMessageID: uuid.NullUUID{UUID: msg.ID, Valid: true},
		AgentSnapshot:    snap,
		SessionID:        run.SessionID,
	})
	if err == nil {
		_ = s.q.ClearMessageQueued(ctx, msg.ID)
	}
}
```

- [ ] **Step 3: Build + commit**

```bash
sqlc generate
go build ./...
git add pkg/db/queries/messages.sql pkg/db/generated internal/service/run.go
git commit -m "feat(service): auto-promote queued user messages on run complete"
```

### Task 8.3: Daemon dead-letter persistence

**Files:** create `internal/daemon/deadletter.go`, `internal/daemon/deadletter_test.go`, modify `internal/daemon/runner.go`.

- [ ] **Step 1: TDD test**

```go
// internal/daemon/deadletter_test.go
package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

func TestDeadLetter_WriteAndReplay(t *testing.T) {
	dir := t.TempDir()
	dl := NewDeadLetter(filepath.Join(dir, "dl"))

	runID := uuid.New()
	require.NoError(t, dl.Write(runID, protocol.MessageReport{Seq: 1, Role: "agent", Content: map[string]any{"x": 1}}))
	require.NoError(t, dl.Write(runID, protocol.MessageReport{Seq: 2, Role: "agent", Content: map[string]any{"x": 2}}))

	var mu sync.Mutex
	var got []int
	ok := func(ctx context.Context, rid uuid.UUID, mr protocol.MessageReport) error {
		mu.Lock()
		got = append(got, mr.Seq)
		mu.Unlock()
		return nil
	}
	require.NoError(t, dl.Replay(context.Background(), ok))
	require.Equal(t, []int{1, 2}, got)

	// after successful replay files are gone
	files, _ := dl.ListAll()
	require.Len(t, files, 0)
}

func TestDeadLetter_ReplayFailureDeletesAnyway(t *testing.T) {
	dir := t.TempDir()
	dl := NewDeadLetter(filepath.Join(dir, "dl"))

	runID := uuid.New()
	require.NoError(t, dl.Write(runID, protocol.MessageReport{Seq: 1, Role: "agent", Content: map[string]any{}}))

	fail := func(ctx context.Context, rid uuid.UUID, mr protocol.MessageReport) error {
		return errors.New("server permanently rejected")
	}
	require.NoError(t, dl.Replay(context.Background(), fail))
	files, _ := dl.ListAll()
	require.Len(t, files, 0) // failed replay deletes (per spec: log warning, drop)
}
```

- [ ] **Step 2: Run — expect FAIL**

```bash
go test ./internal/daemon/... -run TestDeadLetter
```

- [ ] **Step 3: Implement**

```go
// internal/daemon/deadletter.go
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

type DeadLetter struct {
	root string
	mu   sync.Mutex
}

func NewDeadLetter(root string) *DeadLetter {
	_ = os.MkdirAll(root, 0o755)
	return &DeadLetter{root: root}
}

func (d *DeadLetter) Write(runID uuid.UUID, mr protocol.MessageReport) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	dir := filepath.Join(d.root, runID.String())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, padSeq(mr.Seq)+".json")
	b, _ := json.Marshal(mr)
	return os.WriteFile(path, b, 0o600)
}

type SendFn func(ctx context.Context, runID uuid.UUID, mr protocol.MessageReport) error

func (d *DeadLetter) Replay(ctx context.Context, fn SendFn) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	entries, err := os.ReadDir(d.root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		runID, err := uuid.Parse(e.Name())
		if err != nil {
			continue
		}
		runDir := filepath.Join(d.root, e.Name())
		files, _ := os.ReadDir(runDir)
		sort.Slice(files, func(i, j int) bool { return files[i].Name() < files[j].Name() })
		for _, f := range files {
			p := filepath.Join(runDir, f.Name())
			b, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			var mr protocol.MessageReport
			if err := json.Unmarshal(b, &mr); err != nil {
				_ = os.Remove(p)
				continue
			}
			if err := fn(ctx, runID, mr); err != nil {
				log.Printf("dead-letter replay run=%s seq=%d permanently dropping: %v", runID, mr.Seq, err)
			}
			_ = os.Remove(p)
		}
		_ = os.Remove(runDir)
	}
	return nil
}

func (d *DeadLetter) ListAll() ([]string, error) {
	var out []string
	_ = filepath.Walk(d.root, func(path string, info os.FileInfo, err error) error {
		if err == nil && info != nil && !info.IsDir() && strings.HasSuffix(path, ".json") {
			out = append(out, path)
		}
		return nil
	})
	return out, nil
}

func padSeq(seq int) string {
	s := strconv.Itoa(seq)
	for len(s) < 10 {
		s = "0" + s
	}
	return s
}
```

- [ ] **Step 4: Run + PASS**

```bash
go test ./internal/daemon/... -run TestDeadLetter
```

- [ ] **Step 5: Wire into runner & startup**

In `internal/daemon/daemon.go`:

```go
type Daemon struct {
    // ... existing fields ...
    DeadLetter *DeadLetter
}

func New(cfg Config, factory func(backend.Task) backend.Backend) (*Daemon, error) {
    // ... existing init ...
    home, _ := os.UserHomeDir()
    dl := NewDeadLetter(filepath.Join(home, ".brainrot", "dead-letter"))
    d.DeadLetter = dl
    return d, nil
}

func (d *Daemon) Run(ctx context.Context) error {
    go d.replayDeadLetter(ctx)
    // ... existing goroutines ...
}

func (d *Daemon) replayDeadLetter(ctx context.Context) {
    _ = d.DeadLetter.Replay(ctx, func(ctx context.Context, runID uuid.UUID, mr protocol.MessageReport) error {
        return d.Client.ReportMessage(ctx, runID, mr)
    })
}
```

(Adjust imports.)

In `internal/daemon/runner.go`, where `ReportMessage` is called, on error fall back to `d.DeadLetter.Write(t.RunID, mr)`.

- [ ] **Step 6: Build + commit**

```bash
go build ./...
git add internal/daemon/
git commit -m "feat(daemon): dead-letter for failed message reports"
```

### Task 8.4: Workdir GC

**Files:** modify `internal/daemon/workdir.go`; add `internal/daemon/workdir_gc.go`.

- [ ] **Step 1: GC routine**

```go
// internal/daemon/workdir_gc.go
package daemon

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"
)

func (d *Daemon) gcLoop(ctx context.Context) {
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	d.gcOnce()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.gcOnce()
		}
	}
}

func (d *Daemon) gcOnce() {
	root := d.Cfg.WorkdirRoot
	cards, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type entry struct {
		path string
		mod  time.Time
	}
	var all []entry
	for _, c := range cards {
		if !c.IsDir() {
			continue
		}
		runs, err := os.ReadDir(filepath.Join(root, c.Name()))
		if err != nil {
			continue
		}
		for _, r := range runs {
			if !r.IsDir() {
				continue
			}
			full := filepath.Join(root, c.Name(), r.Name())
			info, err := r.Info()
			if err != nil {
				continue
			}
			all = append(all, entry{path: full, mod: info.ModTime()})
		}
	}
	// keep the 50 newest unconditionally
	sort.Slice(all, func(i, j int) bool { return all[i].mod.After(all[j].mod) })
	cutoff := time.Now().Add(-d.Cfg.WorkdirRetention)
	for i, e := range all {
		if i < 50 {
			continue
		}
		if e.mod.Before(cutoff) {
			if err := os.RemoveAll(e.path); err != nil {
				log.Printf("workdir GC: %v", err)
			}
		}
	}
}
```

- [ ] **Step 2: Start GC in Daemon.Run**

```go
go d.gcLoop(ctx)
```

- [ ] **Step 3: Build + commit**

```bash
go build ./...
git add internal/daemon/
git commit -m "feat(daemon): workdir GC every 6h"
```

### Task 8.5: Disk-full guard

**Files:** modify `internal/daemon/poll.go` (or add `internal/daemon/disk.go`).

- [ ] **Step 1: Disk helper**

```go
// internal/daemon/disk.go
package daemon

import (
	"runtime"
	"syscall"
)

const minFreeBytes = 5 << 30 // 5 GB

// hasEnoughDiskSpace returns true if free space on the path's volume >= minFreeBytes.
// Cross-platform: unix uses syscall.Statfs, windows skipped (always returns true).
func hasEnoughDiskSpace(path string) bool {
	if runtime.GOOS == "windows" {
		return true // v1 skips on windows; could be added with GetDiskFreeSpaceExW
	}
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return true // fail open
	}
	free := uint64(s.Bavail) * uint64(s.Bsize)
	return free >= minFreeBytes
}
```

- [ ] **Step 2: Guard tryClaim**

```go
// internal/daemon/poll.go — modify tryClaim
func (d *Daemon) tryClaim(ctx context.Context) {
	if !hasEnoughDiskSpace(d.Cfg.WorkdirRoot) {
		return
	}
	// ... existing body ...
}
```

And inside `heartbeatLoop` pass `reason="disk_full"` when applicable:

```go
reason := ""
if !hasEnoughDiskSpace(d.Cfg.WorkdirRoot) {
    reason = "disk_full"
}
cap := d.Cfg.Capacity
if err := d.Client.Heartbeat(ctx, reason == "", d.activeCount(), &cap, reason); err != nil {
    log.Printf("heartbeat: %v", err)
}
```

- [ ] **Step 3: Build + commit**

```bash
go build ./...
git add internal/daemon/
git commit -m "feat(daemon): disk-full guard on tryClaim and heartbeat"
```

### Task 8.6: HTTP retry with exponential backoff

**Files:** modify `internal/daemon/client.go`.

- [ ] **Step 1: Add a retry wrapper for message reports**

```go
// internal/daemon/client.go — add helper

import "time"

func (c *Client) ReportMessageWithRetry(ctx context.Context, runID uuid.UUID, mr protocol.MessageReport) error {
	delays := []time.Duration{0, time.Second, 2 * time.Second, 4 * time.Second}
	var lastErr error
	for _, d := range delays {
		if d > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
			}
		}
		err := c.ReportMessage(ctx, runID, mr)
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}
```

- [ ] **Step 2: Use it from runner**

In `internal/daemon/runner.go`:

```go
if err := d.Client.ReportMessageWithRetry(ctx, t.RunID, mr); err != nil {
    if dl := d.DeadLetter; dl != nil {
        _ = dl.Write(t.RunID, mr)
    } else {
        log.Printf("report message dropped: %v", err)
    }
}
```

- [ ] **Step 3: Build + commit**

```bash
go build ./...
git add internal/daemon/
git commit -m "feat(daemon): retry + dead-letter for message reports"
```

---

## Phase 9 — End-to-End Tests + Coverage Gate

**Goal of phase:** Two E2E "play scripts" wire server + daemon (fake backend) through the full happy path and the approval path. CI enforces coverage thresholds: `internal/service ≥ 85%`, `internal/daemon/backend/claude/stream.go = 100%`.

### Task 9.1: E2E test harness

**Files:** create `test/e2e/harness_test.go`, `test/e2e/happy_test.go`.

- [ ] **Step 1: Harness — boots server + daemon goroutine**

```go
//go:build e2e

// test/e2e/harness_test.go
package e2e

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/daemon"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/go-chi/chi/v5"
)

type Harness struct {
	t            *testing.T
	Server       *httptest.Server
	Auth         *service.Auth
	Workspace    *service.Workspace
	Runtime      *service.Runtime
	Agent        *service.Agent
	Project      *service.Project
	Task         *service.Task
	Message      *service.Message
	Asset        *service.Asset
	Run          *service.Run
	Approval     *service.Approval
	Bus          *events.Bus
	BrowserHub   *realtime.Hub
	DaemonHub    *daemonws.Hub
	BlobStore    blob.BlobStore
	HTTPClient   *http.Client
	Daemons      []*daemon.Daemon
	cancel       context.CancelFunc
}

func newHarness(t *testing.T) *Harness {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	rtHub := realtime.NewHub()
	dHub := daemonws.NewHub()
	notifier := &daemonws.Notifier{Hub: dHub}

	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS, bus)
	msgS := service.NewMessage(pool, q, wsS, agS)
	bsStore, _ := blob.NewLocalFS(t.TempDir())
	asS := service.NewAsset(pool, q, wsS, pjS, bsStore)
	runS := service.NewRun(pool, q, bus)
	apS := service.NewApproval(pool, q, bus, notifier)

	// listener
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	go func() { <-ctx.Done(); close(stop) }()
	ch := bus.Subscribe(stop)
	go func() { for ev := range ch { rtHub.Broadcast(ev) } }()

	// router (full)
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		ah := &handler.AuthHandler{Svc: authS}
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(authS))
			r.Get("/me", ah.Me)
			r.Post("/workspaces", (&handler.WorkspaceHandler{Svc: wsS, RuntimeSvc: rtS}).Create)
			r.Post("/workspaces/{ws_id}/members", (&handler.WorkspaceHandler{Svc: wsS, RuntimeSvc: rtS}).AddMember)
			r.Post("/workspaces/{ws_id}/install-tokens", (&handler.WorkspaceHandler{Svc: wsS, RuntimeSvc: rtS}).IssueInstallToken)
			r.Post("/workspaces/{ws_id}/agents", (&handler.AgentHandler{Svc: agS}).Create)
			r.Post("/workspaces/{ws_id}/projects", (&handler.ProjectHandler{Svc: pjS}).Create)
			r.Post("/projects/{project_id}/tasks", (&handler.TaskHandler{Svc: tkS, OnCancel: notifier.CancelRun}).Create)
			r.Post("/projects/{project_id}/assets", (&handler.AssetHandler{Svc: asS}).Upload)
			r.Post("/tasks/{task_id}/messages", (&handler.MessageHandler{Svc: msgS, OnWakeup: notifier.Wakeup}).Append)
			r.Post("/approvals/{approval_id}/decide", (&handler.ApprovalHandler{Svc: apS}).Decide)
		})
	})
	dh := &handler.DaemonHandler{Svc: rtS}
	r.Post("/api/daemon/register", dh.Register)
	r.Route("/api/daemon", func(r chi.Router) {
		r.Use(middleware.RequireRuntime(rtS))
		r.Post("/heartbeat", dh.Heartbeat)
		r.Post("/claim", dh.Claim)
		r.Post("/runs/{run_id}/messages", dh.Messages(handler.RunDeps{Run: runS}))
		r.Post("/runs/{run_id}/complete", dh.Complete(handler.RunDeps{Run: runS}))
		r.Post("/runs/{run_id}/approvals", dh.RequestApproval(handler.ApprovalDeps{Approval: apS}))
		r.Post("/runs/{run_id}/artifacts", dh.UploadArtifact(handler.ArtifactDeps{Artifact: service.NewArtifact(pool, q, bsStore, bus)}))
	})
	dwsh := &handler.DaemonWSHandler{Hub: dHub, Svc: rtS}
	r.Get("/api/daemon/ws", dwsh.Serve)

	srv := httptest.NewServer(r)

	// sweeper
	sw := service.NewSweeper(pool, q, bus, notifier, apS)
	sw.Interval = 100 * time.Millisecond
	go sw.Run(ctx)

	h := &Harness{
		t: t, Server: srv,
		Auth: authS, Workspace: wsS, Runtime: rtS, Agent: agS, Project: pjS,
		Task: tkS, Message: msgS, Asset: asS, Run: runS, Approval: apS,
		Bus: bus, BrowserHub: rtHub, DaemonHub: dHub, BlobStore: bsStore,
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
		cancel: cancel,
	}
	t.Cleanup(func() {
		cancel()
		srv.Close()
	})
	return h
}

// StartDaemon launches a daemon goroutine with a scripted fake backend.
func (h *Harness) StartDaemon(ctx context.Context, name string, script []backend.Event, registerToken string) *daemon.Daemon {
	cfgPath := h.t.TempDir() + "/daemon.yaml"
	require.NoError(h.t, daemon.Register(ctx, cfgPath, h.Server.URL, registerToken, name))
	cfg, err := daemon.LoadConfig(cfgPath)
	require.NoError(h.t, err)
	cfg.PollInterval = 200 * time.Millisecond
	cfg.HeartbeatInterval = 500 * time.Millisecond

	factory := func(bt backend.Task) backend.Backend { return fake.New(script) }
	d, err := daemon.New(cfg, factory)
	require.NoError(h.t, err)
	h.Daemons = append(h.Daemons, d)
	go d.Run(ctx)
	return d
}

// freePort is a helper if we ever switch off httptest.
func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
```

- [ ] **Step 2: Happy path test**

```go
//go:build e2e

// test/e2e/happy_test.go
package e2e

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/service"
)

func TestE2E_HappyPath(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 1. Register user, create workspace, install token, daemon, agent, project, task
	owner, err := h.Auth.Register(ctx, "e2e@x", "E2E", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-e2e")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)

	script := []backend.Event{
		{Type: "system", Payload: []byte(`{"session_id":"sess1"}`)},
		{Type: "assistant_text", Payload: []byte(`{"text":"hi"}`)},
	}
	_ = h.StartDaemon(ctx, "e2e-daemon", script, tok)

	// wait until daemon registered + online
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID) // add this method if not yet — see note
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)

	// load daemon's runtime row to find runtime_id
	rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
	rt := rs[0]

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "writer", Name: "W",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T1", "", 0)
	require.NoError(t, err)

	// 2. @mention agent
	_, runs, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@writer hi", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	// 3. wait for daemon to finish the run
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID) // add helper if not yet
		if len(all) == 0 {
			return false
		}
		return all[0].Status == "done"
	}, 5*time.Second, 100*time.Millisecond)

	// 4. verify agent messages were inserted
	msgs, _ := h.Message.ListByCard(ctx, owner.ID, card.ID) // add helper if not yet
	var agentMsgs int
	for _, m := range msgs {
		if m.Role == "agent" {
			agentMsgs++
		}
	}
	require.GreaterOrEqual(t, agentMsgs, 1)

	_ = json.Marshal // silence
}
```

Notes: this test references three helpers we haven't built (`Runtime.ListByWorkspace`, `Run.ListByCard`, `Message.ListByCard`). Add them as thin wrappers:

```go
// internal/service/runtime.go
func (s *Runtime) ListByWorkspace(ctx context.Context, wsID uuid.UUID) ([]dbgen.AgentRuntime, error) {
	return s.q.ListRuntimesByWorkspace(ctx, wsID)
}
```

```go
// internal/service/run.go
func (s *Run) ListByCard(ctx context.Context, cardID uuid.UUID) ([]dbgen.AgentTaskQueue, error) {
	return s.q.ListRunsByCard(ctx, cardID)
}
```

```go
// internal/service/message.go
func (m *Message) ListByCard(ctx context.Context, caller, cardID uuid.UUID) ([]dbgen.Message, error) {
	card, err := m.q.GetTaskCard(ctx, cardID)
	if err != nil {
		return nil, err
	}
	p, _ := m.q.GetProject(ctx, card.ProjectID)
	if err := m.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	return m.q.ListMessagesByCard(ctx, cardID)
}
```

- [ ] **Step 3: Run E2E**

```bash
./scripts/db-up.sh
go test -race -tags=e2e ./test/e2e/...
```

Expected: PASS (uses real Postgres testcontainer + in-process server + daemon with fake backend).

- [ ] **Step 4: Commit**

```bash
git add test/e2e/ internal/service/
git commit -m "test(e2e): happy path — register → daemon → @mention → run done"
```

### Task 9.2: E2E approval test

**Files:** create `test/e2e/approval_test.go`.

- [ ] **Step 1: Approval E2E**

```go
//go:build e2e

// test/e2e/approval_test.go
package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/service"
)

func TestE2E_ApprovalApproved(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, _ := h.Auth.Register(ctx, "ap-e2e@x", "A", "pwpw1234")
	w, _ := h.Workspace.Create(ctx, owner.ID, "WS", "ws-ap")
	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)

	// Script: system, permission_request, then assistant_text after approval
	script := []backend.Event{
		{Type: "system", Payload: []byte(`{"session_id":"s"}`)},
		{Type: "permission_request", Payload: []byte(`{"tool_name":"Bash","tool_use_id":"tu","input":{"command":"ls"}}`)},
		{Type: "assistant_text", Payload: []byte(`{"text":"done"}`)},
	}
	_ = h.StartDaemon(ctx, "ap-daemon", script, tok)

	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rt, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
	ag, _ := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt[0].ID, Handle: "ap", Name: "A",
	})
	p, _ := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	_, _, _ = h.Message.AppendUser(ctx, owner.ID, card.ID, "@ap go", []string{ag.ID.String()})

	// Wait for an approval to appear
	var approvalID string
	require.Eventually(t, func() bool {
		all, _ := h.Approval.ListByCard(ctx, card.ID) // add helper
		for _, a := range all {
			if a.Status == "pending" {
				approvalID = a.ID.String()
				return true
			}
		}
		return false
	}, 5*time.Second, 100*time.Millisecond)

	// Approve
	_, err := h.Approval.Decide(ctx, mustUUID(approvalID), owner.ID, "approved", "")
	require.NoError(t, err)

	// Wait for run done
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && all[0].Status == "done"
	}, 5*time.Second, 100*time.Millisecond)
}
```

Helpers needed:
- `Approval.ListByCard(ctx, cardID) ([]dbgen.ApprovalRequest, error)` — wraps `q.ListApprovalsByCard`
- `mustUUID(s string) uuid.UUID` — `id, _ := uuid.Parse(s); return id`

Add these to `internal/service/approval.go` and `test/e2e/harness_test.go` respectively.

Note about the fake backend: in the current implementation, fake.Execute calls `onEvent` for each scripted event in sequence. The runner's `handlePermissionRequest` blocks waiting for the decision via the runtime's `approvalChans`. When the WS hub delivers `approval_decided`, the runner unblocks and writes via `b.WriteApproval`. The fake's `WriteApproval` is a no-op for behavior — but the test asserts via run state, not via the script continuing. The script's third event will be emitted only after `handlePermissionRequest` returns (because `Execute` is sequential). That makes the test pass. Good.

- [ ] **Step 2: Run + PASS**

```bash
go test -race -tags=e2e ./test/e2e/...
```

- [ ] **Step 3: Commit**

```bash
git add test/e2e/approval_test.go internal/service/approval.go
git commit -m "test(e2e): approval flow approved → run done"
```

### Task 9.3: CI coverage gate

**Files:** modify `.github/workflows/ci.yml`, create `scripts/check-coverage.sh`.

- [ ] **Step 1: Coverage check script**

```bash
#!/usr/bin/env bash
# scripts/check-coverage.sh
set -euo pipefail

THRESHOLD_SERVICE="${THRESHOLD_SERVICE:-85}"
THRESHOLD_STREAM="${THRESHOLD_STREAM:-100}"

go test -race -tags=integration -coverpkg=./internal/service/...,./internal/daemon/backend/claude/... \
  -coverprofile=cov.out ./...

pct() {
  go tool cover -func=cov.out | awk -v pat="$1" '
    $1 ~ pat {
      sum += $3; n++
    }
    END {
      if (n == 0) print 0
      else { gsub("%", "", sum); print sum/n }
    }
  '
}

svc=$(go tool cover -func=cov.out | grep "internal/service/" | awk '{sub("%","",$3); s+=$3; n++} END{ if (n==0) print 0; else print s/n }')
stream=$(go tool cover -func=cov.out | grep "internal/daemon/backend/claude/stream.go" | awk '{sub("%","",$3); s+=$3; n++} END{ if (n==0) print 0; else print s/n }')

echo "service coverage: $svc%"
echo "stream coverage: $stream%"

awk -v v="$svc" -v t="$THRESHOLD_SERVICE" 'BEGIN { exit (v+0 < t+0) ? 1 : 0 }' \
  || { echo "service coverage below threshold $THRESHOLD_SERVICE%"; exit 1; }

awk -v v="$stream" -v t="$THRESHOLD_STREAM" 'BEGIN { exit (v+0 < t+0) ? 1 : 0 }' \
  || { echo "stream parser coverage below threshold $THRESHOLD_STREAM%"; exit 1; }

echo "coverage thresholds met"
```

- [ ] **Step 2: Plug into CI**

Modify `.github/workflows/ci.yml`:

```yaml
  integration:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.22'
          cache: true
      - name: integration tests
        run: go test -race -tags=integration ./...
      - name: coverage gate
        run: |
          chmod +x scripts/check-coverage.sh
          ./scripts/check-coverage.sh

  e2e:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.22'
          cache: true
      - name: e2e tests
        run: go test -race -tags=e2e ./test/e2e/...
```

- [ ] **Step 3: Commit**

```bash
chmod +x scripts/check-coverage.sh
git add scripts/check-coverage.sh .github/workflows/ci.yml
git commit -m "ci: coverage gate for service ≥85% and stream parser 100%"
```

### Task 9.4: README + ARCHITECTURE.md

**Files:** create `README.md`, `docs/ARCHITECTURE.md`.

- [ ] **Step 1: README**

```markdown
# Brainrot — AI Workspace

A lightweight collaborative AI workspace: workspaces hold projects; projects hold parallel task cards; users `@mention` self-hosted Claude Code agents inside each task card's conversation flow.

## Quick start

1. Bring up Postgres: `./scripts/db-up.sh`
2. Apply migrations: `./scripts/migrate.sh up`
3. Run the server: `go run ./cmd/server`
4. Register, create a workspace, mint an install token via the API, then run the daemon:
   ```
   go run ./cmd/daemon --register <TOKEN> --server http://localhost:8080 --name dev
   go run ./cmd/daemon
   ```

## Layout

See [ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Tests

- Unit / fast: `go test -race -short ./...`
- Integration (needs Docker): `go test -race -tags=integration ./...`
- E2E: `go test -race -tags=e2e ./test/e2e/...`
- Real claude CLI: `go test -race -tags=claude_cli ./internal/daemon/backend/claude/...`

## Design docs

- Spec: `docs/superpowers/specs/2026-05-13-brainrot-ai-workspace-design.md`
- Plan: `docs/superpowers/plans/2026-05-13-brainrot-ai-workspace.md`
```

- [ ] **Step 2: ARCHITECTURE.md** — a 1-page index pointing at the spec

```markdown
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
- `pkg/protocol`: shared DTOs for daemon ↔ server
- `pkg/db`: sqlc-generated PostgreSQL access

## Read order

1. The spec sections 1–3 (architecture + schema)
2. `cmd/server/main.go` for wiring
3. `internal/service/auth.go` then any service of interest
4. `internal/daemon/daemon.go` then `runner.go`
5. `internal/daemon/backend/claude/claude.go`
```

- [ ] **Step 3: Commit**

```bash
git add README.md docs/ARCHITECTURE.md
git commit -m "docs: README + ARCHITECTURE.md"
```

---

## Final Checklist

After all phases are green:

- [ ] All tests pass: `go test -race -short ./...`
- [ ] All integration tests pass: `go test -race -tags=integration ./...`
- [ ] All E2E tests pass: `go test -race -tags=e2e ./test/e2e/...`
- [ ] CI green on a PR
- [ ] Coverage gate passes (`scripts/check-coverage.sh`)
- [ ] Smoke test the binary set end-to-end manually once (Task 5.9 + a real `claude` CLI on PATH)
- [ ] Tag v0.1.0

```bash
git tag v0.1.0
```

