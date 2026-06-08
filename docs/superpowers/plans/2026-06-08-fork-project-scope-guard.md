# Fork Project-Scope Guard Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Stop a forked project's manager agent (Jeff) from creating/dispatching task cards into the *source* project it was forked from.

**Architecture:** Three layers of defense. **(B, root cause)** Scope each per-run PAT to the run's originating project; the server then rejects any `task create` / `--mention-agent` dispatch whose target project ≠ the run's own project. **(A, sanitize source)** During fork, rewrite the source project's `project_id` and source card UUIDs that survive verbatim in cloned message *free text* (`content.text`) so the cloned history no longer carries stale ids. **(C, behavior)** Harden Jeff's CLAUDE.md so it only ever trusts `$PROJECT_ID` and never scrapes ids out of history.

**Product decision (locked):** Agents are confined to their own run's project — **一刀切, no white-list**. An agent run may create/dispatch only within the project of the card it was woken on (any sibling card in *that* project is fine; any other project is rejected).

**Tech Stack:** Go 1.25.3, pgx/v5, sqlc, chi router. Postgres 17 on host `:5433`. Tests: `go test -short ./...` + `go test -tags=integration ./...` (Docker). Migration numbering continues from `000018` → **`000019`**.

---

## Background: the bug (verified)

- `ForkTemplate` (`internal/service/project_marketplace.go:653`) clones the source project's **full chat history**. Its remap functions `remapContentIDsToHandles` (`:583`) and `remapContentHandlesToIDs` (`:1005`) rewrite only `content.mentions[]` and `content.payload.agent_id`, and strip `payload.approval_id`. **They never touch `content.text`.**
- Jeff's plan/dispatch prose embeds the source project's `project_id` and sibling card UUIDs as plain text inside `content.text` (jeff/CLAUDE.md §3.2 / §6 templates).
- The daemon stamps the **correct** (fork's) project id into `task_context.md` (`internal/service/runtime.go:319-323` reads `card.ProjectID` server-side at claim time; the `agent_task_queue` table has no project_id column to go stale). So Jeff *has* a correct `$PROJECT_ID` — it just also reads stale ids from history and sometimes uses those.
- Server-side, `Task.Create` (`internal/service/task.go:32`) trusts the `projectID` argument and gates only on workspace-level RBAC. Because the user forked into their *own* workspace, Jeff's owner has owner/editor on both source and fork → RBAC does not block the cross-project write.
- Two leak vectors:
  1. `brainrot task create --project <STALE>` → `POST /api/v1/projects/<STALE>/tasks` → `Task.Create`.
  2. `brainrot task dispatch <STALE_CARD>` / `message append --mention-agent` → `POST /api/v1/tasks/<STALE_CARD>/messages` → `Message.AppendUser`; the run lands in that card's (source) project.

## File structure (what each change owns)

- `migrations/000019_auth_token_run_project.up.sql` / `.down.sql` — add nullable `run_project_id UUID` to `auth_token`. NULL = human/general token (unscoped). Non-NULL = per-run agent token confined to that project.
- `pkg/db/queries/auth_token.sql` — extend `CreateAuthToken` to accept `run_project_id`; extend `GetAuthTokenByHash` to return it. Regen via sqlc.
- `internal/service/auth.go` — `CreatePAT` gains a `runProjectID *uuid.UUID` param; `ValidatePAT` returns it; `User`/result plumbing.
- `internal/handler/middleware/auth.go` — new ctx key `runProjectKey`; `RunProjectFromCtx(ctx) (uuid.UUID, bool)`; set it when a scoped PAT authenticates.
- `internal/service/runtime.go` — `ClaimTasks` mints the per-run PAT **scoped to `projectID`** (the value it already resolves at `:319`).
- `internal/service/errors.go` (or task.go local sentinel) — `ErrProjectScopeViolation`.
- `internal/service/task.go` — `Task.Create` enforces scope when ctx carries a run project.
- `internal/service/message.go` — `Message.AppendUser` enforces scope when ctx carries a run project (compares against `card.ProjectID`).
- `internal/handler/task.go` & `internal/handler/message.go` — map `ErrProjectScopeViolation` → HTTP 403.
- `internal/service/project_marketplace.go` — fork-time text sanitation (A): rewrite source `project_id` + source card UUIDs out of cloned `content.text`.
- `internal/assets/agents/jeff/CLAUDE.md` — (C) trust-`$PROJECT_ID`-only rules.

---

## Task 1: Migration — scope column on auth_token

**Files:**
- Create: `migrations/000019_auth_token_run_project.up.sql`
- Create: `migrations/000019_auth_token_run_project.down.sql`

- [ ] **Step 1: Write the up migration**

```sql
-- Per-run agent PATs (minted in runtime.ClaimTasks) are confined to the project
-- of the run they belong to. NULL = an unscoped token (human CLI / browser PAT):
-- those keep their existing workspace-RBAC-only behavior. A non-NULL value means
-- "this token may only create/dispatch cards within this project" — enforced in
-- the service layer, see Task 5/6.
ALTER TABLE auth_token
  ADD COLUMN run_project_id UUID REFERENCES project(id) ON DELETE CASCADE;
```

- [ ] **Step 2: Write the down migration**

```sql
ALTER TABLE auth_token DROP COLUMN IF EXISTS run_project_id;
```

- [ ] **Step 3: Apply and verify**

Run:
```bash
cd backend && ./scripts/migrate.sh up
docker exec backend-postgres-1 psql -U brainrot -d brainrot -c "\d auth_token" | grep run_project_id
```
Expected: a `run_project_id | uuid` row in the table description.

- [ ] **Step 4: Commit**

```bash
git add migrations/000019_auth_token_run_project.up.sql migrations/000019_auth_token_run_project.down.sql
git commit -m "feat: add run_project_id scope column to auth_token (000019)"
```

---

## Task 2: sqlc — carry run_project_id through queries

**Files:**
- Modify: `pkg/db/queries/auth_token.sql` (the `CreateAuthToken` and `GetAuthTokenByHash` queries)
- Regenerate: `pkg/db/generated/*` via sqlc

- [ ] **Step 1: Locate the existing queries**

Run:
```bash
cd backend && grep -n "CreateAuthToken\|GetAuthTokenByHash" pkg/db/queries/auth_token.sql
```
Expected: the two named queries exist.

- [ ] **Step 2: Edit `CreateAuthToken` to include the new column**

Update the `-- name: CreateAuthToken :one` INSERT to add `run_project_id` as the last column and a new positional param. Example shape (match the file's existing column order/style):

```sql
-- name: CreateAuthToken :one
INSERT INTO auth_token (user_id, name, token_hash, prefix, expires_at, run_project_id)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, user_id, name, prefix, expires_at, revoked_at, last_used_at, created_at;
```

- [ ] **Step 3: Edit `GetAuthTokenByHash` to return the new column**

Add `run_project_id` to its `RETURNING`/`SELECT` list so `ValidatePAT` can read it:

```sql
-- name: GetAuthTokenByHash :one
SELECT id, user_id, name, prefix, expires_at, revoked_at, last_used_at, created_at, run_project_id
FROM auth_token
WHERE token_hash = $1
  AND revoked_at IS NULL
  AND (expires_at IS NULL OR expires_at > now());
```
(Preserve the file's existing WHERE clauses — copy them verbatim, only add the column to the projection.)

- [ ] **Step 4: Regenerate sqlc**

Run:
```bash
cd backend && sqlc generate
```
Expected: no errors; `pkg/db/generated/auth_token.sql.go` now has `RunProjectID *uuid.UUID` on `CreateAuthTokenParams` and on the `GetAuthTokenByHashRow`.

- [ ] **Step 5: Verify it compiles**

Run: `cd backend && go build ./...`
Expected: build fails ONLY where `CreateAuthToken`/`CreatePAT` callers now miss the new field — those are fixed in Task 3/4. If it fails elsewhere, stop and investigate.

- [ ] **Step 6: Commit**

```bash
git add pkg/db/queries/auth_token.sql pkg/db/generated/
git commit -m "feat: thread run_project_id through auth_token sqlc queries"
```

---

## Task 3: auth service — mint & read scoped PATs

**Files:**
- Modify: `internal/service/auth.go` (`CreatePAT` :127, `ValidatePAT` :201, `User` :27)
- Test: `internal/service/auth_test.go` (integration-tagged)

- [ ] **Step 1: Write the failing test**

Add to `internal/service/auth_test.go` (file already `//go:build integration` — match its harness/helpers):

```go
func TestCreatePAT_ScopedToProject_RoundTrips(t *testing.T) {
	ctx := context.Background()
	a := newTestAuth(t) // existing helper in this test file
	u := createTestUser(t, a)
	proj := createTestProject(t) // existing helper; returns a project with .ID

	res, err := a.CreatePAT(ctx, u.ID, "agent-run-test", nil, &proj.ID)
	require.NoError(t, err)

	got, err := a.ValidatePAT(ctx, res.Token)
	require.NoError(t, err)
	require.NotNil(t, got.RunProjectID)
	require.Equal(t, proj.ID, *got.RunProjectID)
}

func TestCreatePAT_Unscoped_HasNilProject(t *testing.T) {
	ctx := context.Background()
	a := newTestAuth(t)
	u := createTestUser(t, a)

	res, err := a.CreatePAT(ctx, u.ID, "human-cli", nil, nil)
	require.NoError(t, err)

	got, err := a.ValidatePAT(ctx, res.Token)
	require.NoError(t, err)
	require.Nil(t, got.RunProjectID)
}
```

(If helper names differ in the file, adapt — `createTestProject` may need adding; create the minimal one mirroring existing helpers.)

- [ ] **Step 2: Run to verify it fails**

Run: `cd backend && go test -tags=integration -run 'TestCreatePAT_Scoped|TestCreatePAT_Unscoped' ./internal/service/...`
Expected: FAIL — `CreatePAT` takes 4 args not 5; `User` has no `RunProjectID`.

- [ ] **Step 3: Add `RunProjectID` to `User`**

In `internal/service/auth.go`, extend the `User` struct (`:27`):

```go
type User struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
	Name  string    `json:"name"`
	// RunProjectID is set ONLY when the request authenticated with a per-run
	// agent PAT scoped to a project (see runtime.ClaimTasks). nil for human
	// sessions and unscoped PATs. Carries the scope from auth → handlers.
	RunProjectID *uuid.UUID `json:"-"`
}
```

- [ ] **Step 4: Update `CreatePAT` signature + insert**

Change `CreatePAT` (`:127`) to accept `runProjectID *uuid.UUID` and pass it into `CreateAuthTokenParams`:

```go
func (a *Auth) CreatePAT(ctx context.Context, userID uuid.UUID, name string, expiresAt *time.Time, runProjectID *uuid.UUID) (CreatePATResult, error) {
	token, hash, err := auth.GeneratePAT()
	if err != nil {
		return CreatePATResult{}, err
	}
	row, err := a.q.CreateAuthToken(ctx, dbgen.CreateAuthTokenParams{
		UserID:       userID,
		Name:         name,
		TokenHash:    hash,
		Prefix:       auth.PATPublicIdent(token),
		ExpiresAt:    expiresAt,
		RunProjectID: runProjectID,
	})
	if err != nil {
		return CreatePATResult{}, err
	}
	// ... unchanged result mapping ...
}
```

- [ ] **Step 5: Update `ValidatePAT` to return the scope**

In `ValidatePAT` (`:201`), copy `row.RunProjectID` onto the returned `User`:

```go
	return User{ID: u.ID, Email: u.Email, Name: u.Name, RunProjectID: row.RunProjectID}, nil
```

- [ ] **Step 6: Fix the other `CreatePAT` callers (compile-driven)**

Run: `cd backend && go build ./... 2>&1 | grep CreatePAT`
For every caller (the PAT handler in `internal/handler/*` that mints human PATs, and `runtime.ClaimTasks`), add a trailing `nil` for now (runtime.go gets the real value in Task 7). Human-token mint path passes `nil`.

- [ ] **Step 7: Run tests to verify they pass**

Run: `cd backend && go test -tags=integration -run 'TestCreatePAT_Scoped|TestCreatePAT_Unscoped' ./internal/service/...`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/service/auth.go internal/service/auth_test.go internal/handler/
git commit -m "feat: scoped per-run PATs (CreatePAT runProjectID + ValidatePAT returns it)"
```

---

## Task 4: middleware — expose run-project on the request context

**Files:**
- Modify: `internal/handler/middleware/auth.go`
- Test: `internal/handler/middleware/auth_test.go` (create if absent; unit-level, no DB needed if you inject a fake — otherwise integration)

- [ ] **Step 1: Write the failing test**

Create `internal/handler/middleware/auth_run_project_test.go`:

```go
package middleware

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestRunProjectFromCtx_PresentAndAbsent(t *testing.T) {
	// absent
	_, ok := RunProjectFromCtx(context.Background())
	require.False(t, ok)

	// present
	pid := uuid.New()
	ctx := context.WithValue(context.Background(), runProjectKey, pid)
	got, ok := RunProjectFromCtx(ctx)
	require.True(t, ok)
	require.Equal(t, pid, got)
}
```

- [ ] **Step 2: Run to verify it fails**

Run: `cd backend && go test -run TestRunProjectFromCtx ./internal/handler/middleware/...`
Expected: FAIL — `runProjectKey` / `RunProjectFromCtx` undefined.

- [ ] **Step 3: Add the ctx key + accessor + wiring**

In `internal/handler/middleware/auth.go`:

```go
const (
	userKey         ctxKey = 1
	authViaPATKey   ctxKey = 2
	runProjectKey   ctxKey = 3
)
```

Inside `RequireSession`, after resolving `u` via PAT, propagate the scope:

```go
		ctx = context.WithValue(ctx, userKey, u)
		if viaPAT {
			ctx = context.WithValue(ctx, authViaPATKey, true)
			if u.RunProjectID != nil {
				ctx = context.WithValue(ctx, runProjectKey, *u.RunProjectID)
			}
		}
```

Add the accessor near `IsAuthViaPAT`:

```go
// RunProjectFromCtx returns the project a per-run agent PAT is confined to,
// and true if the request authenticated with such a scoped token. Returns
// (uuid.Nil, false) for human sessions and unscoped PATs — those are NOT
// project-confined and keep workspace-RBAC-only behavior.
func RunProjectFromCtx(ctx context.Context) (uuid.UUID, bool) {
	v, ok := ctx.Value(runProjectKey).(uuid.UUID)
	return v, ok
}
```

- [ ] **Step 4: Run to verify it passes**

Run: `cd backend && go test -run TestRunProjectFromCtx ./internal/handler/middleware/...`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/middleware/auth.go internal/handler/middleware/auth_run_project_test.go
git commit -m "feat: expose run-scoped project id on request context"
```

---

## Task 5: enforce scope in Task.Create

**Files:**
- Modify: `internal/service/errors.go` (add sentinel) and `internal/service/task.go` (`Task.Create` :32)
- Modify: `internal/handler/task.go` (`Create` :25 → 403 mapping)
- Test: `internal/service/task_test.go` (integration)

- [ ] **Step 1: Add the sentinel**

Add to `internal/service/errors.go`. Note: sibling sentinels `ErrForbidden` / `ErrInvalidArg` currently live in `internal/service/workspace.go:15-17` (package-level `var` block) — either location compiles since they share the `service` package; `errors.go` is the cleaner home for a cross-feature sentinel:

```go
// ErrProjectScopeViolation is returned when a request authenticated with a
// per-run agent PAT (confined to one project) tries to act on a DIFFERENT
// project. Maps to HTTP 403. Human sessions / unscoped PATs never hit this.
var ErrProjectScopeViolation = errors.New("service: action outside run's project scope")
```

- [ ] **Step 2: Write the failing test**

In `internal/service/task_test.go`:

```go
func TestTaskCreate_RunScopedToOtherProject_Rejected(t *testing.T) {
	ctx := context.Background()
	env := newTaskTestEnv(t) // existing harness: gives ws, two projects, an owner
	owner := env.owner
	source := env.projectA // pretend the run belongs here
	fork := env.projectB   // ... but it tries to write here

	// Simulate a run-scoped request: ctx carries source as the run's project.
	scoped := withRunProject(ctx, source.ID) // test helper: context.WithValue(ctx, ... ) — see Step 3

	_, err := env.task.Create(scoped, owner.ID, fork.ID, "t", "s", 0)
	require.ErrorIs(t, err, service.ErrProjectScopeViolation)
}

func TestTaskCreate_RunScopedToSameProject_Allowed(t *testing.T) {
	ctx := context.Background()
	env := newTaskTestEnv(t)
	scoped := withRunProject(ctx, env.projectA.ID)
	_, err := env.task.Create(scoped, env.owner.ID, env.projectA.ID, "t", "s", 0)
	require.NoError(t, err)
}

func TestTaskCreate_NoRunScope_Allowed(t *testing.T) {
	ctx := context.Background() // no run scope → human/unscoped, unaffected
	env := newTaskTestEnv(t)
	_, err := env.task.Create(ctx, env.owner.ID, env.projectB.ID, "t", "s", 0)
	require.NoError(t, err)
}
```

The service reads the scope from ctx via `middleware.RunProjectFromCtx`. To avoid an import cycle (service importing handler/middleware), define the ctx accessor in a neutral place: add a tiny `internal/service/runscope.go` that re-declares the same context key contract. **Decision: the canonical key lives in `middleware`; service reads it through a small shared package `internal/runscope` to avoid the cycle.** See Step 3.

- [ ] **Step 3: Create the shared run-scope context package**

To keep both `middleware` (sets) and `service` (reads) free of an import cycle, create `internal/runscope/runscope.go`:

```go
// Package runscope carries the per-run agent project scope on a context.
// Set by handler middleware after a scoped PAT authenticates; read by the
// service layer to confine an agent run's writes to its own project.
package runscope

import (
	"context"

	"github.com/google/uuid"
)

type ctxKey int

const projectKey ctxKey = 1

func WithProject(ctx context.Context, projectID uuid.UUID) context.Context {
	return context.WithValue(ctx, projectKey, projectID)
}

// Project returns the run's confined project and true when the request was
// authenticated with a per-run agent PAT. (uuid.Nil, false) otherwise.
func Project(ctx context.Context) (uuid.UUID, bool) {
	v, ok := ctx.Value(projectKey).(uuid.UUID)
	return v, ok
}
```

Then update Task 4: `middleware.RunProjectFromCtx` and the `RequireSession` setter both delegate to `runscope` (set via `runscope.WithProject`, read via `runscope.Project`). Replace the locally-defined `runProjectKey` usage in middleware with `runscope`. The middleware test from Task 4 still passes (adjust it to use `runscope.WithProject`). The `withRunProject` test helper here = `runscope.WithProject`.

- [ ] **Step 4: Run to verify it fails**

Run: `cd backend && go test -tags=integration -run 'TestTaskCreate_RunScoped|TestTaskCreate_NoRunScope' ./internal/service/...`
Expected: FAIL — no scope check yet; the "other project" case wrongly succeeds.

- [ ] **Step 5: Implement the guard in `Task.Create`**

In `internal/service/task.go`, at the top of `Create` (after parsing, before/after the existing RBAC — put it right after `proj.Get` so we 403 a cross-project agent write even if RBAC would pass):

```go
func (s *Task) Create(ctx context.Context, caller, projectID uuid.UUID, title, summary string, sortOrder float64) (dbgen.TaskCard, error) {
	if rp, ok := runscope.Project(ctx); ok && rp != projectID {
		return dbgen.TaskCard{}, ErrProjectScopeViolation
	}
	p, err := s.proj.Get(ctx, caller, projectID)
	// ... unchanged ...
}
```

Add the import `"github.com/zhangtema/brainrot/internal/runscope"`.

- [ ] **Step 6: Run to verify it passes**

Run: `cd backend && go test -tags=integration -run 'TestTaskCreate_RunScoped|TestTaskCreate_NoRunScope' ./internal/service/...`
Expected: PASS (3 tests).

- [ ] **Step 7: Map the sentinel to 403 in the handler**

In `internal/handler/task.go` `Create` (`:33`):

```go
	tc, err := h.Svc.Create(r.Context(), caller, pid, req.Title, req.Summary, req.SortOrder)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrProjectScopeViolation) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
```

Add `errors` and `service` imports if missing (the file already imports `service`).

- [ ] **Step 8: Commit**

```bash
git add internal/runscope/ internal/service/errors.go internal/service/task.go internal/service/task_test.go internal/handler/task.go internal/handler/middleware/
git commit -m "feat: confine agent-run task.create to the run's own project (B)"
```

---

## Task 6: enforce scope in Message.AppendUser (dispatch vector)

**Files:**
- Modify: `internal/service/message.go` (`AppendUser` :67)
- Modify: `internal/handler/message.go` (403 mapping on the append/dispatch route)
- Test: `internal/service/message_test.go` (integration)

- [ ] **Step 1: Write the failing test**

In `internal/service/message_test.go`:

```go
func TestAppendUser_RunScopedToOtherProjectCard_Rejected(t *testing.T) {
	ctx := context.Background()
	env := newMessageTestEnv(t) // ws + projectA(card A) + projectB(card B) + bound agent in B
	// run belongs to projectA; tries to dispatch onto a card in projectB
	scoped := runscope.WithProject(ctx, env.projectA.ID)

	_, _, err := env.msg.AppendUser(scoped, env.owner.ID, env.cardInB.ID, "go", []string{env.agentInB.ID.String()})
	require.ErrorIs(t, err, service.ErrProjectScopeViolation)
}

func TestAppendUser_RunScopedToSameProjectCard_Allowed(t *testing.T) {
	ctx := context.Background()
	env := newMessageTestEnv(t)
	scoped := runscope.WithProject(ctx, env.projectA.ID)
	// a sibling card in the SAME project (projectA) is fine
	_, _, err := env.msg.AppendUser(scoped, env.owner.ID, env.siblingCardInA.ID, "go", nil)
	require.NoError(t, err)
}
```

- [ ] **Step 2: Run to verify it fails**

Run: `cd backend && go test -tags=integration -run 'TestAppendUser_RunScoped' ./internal/service/...`
Expected: FAIL — cross-project dispatch wrongly succeeds.

- [ ] **Step 3: Implement the guard in `AppendUser`**

In `internal/service/message.go`, after `card`/`proj` are loaded (`:79`, inside the tx) and before the RBAC check, add:

```go
	if rp, ok := runscope.Project(ctx); ok && rp != card.ProjectID {
		return dbgen.Message{}, nil, ErrProjectScopeViolation
	}
```

Add the `runscope` import. (Placing it after `GetTaskCard` means we have `card.ProjectID`; placing it before `requireRole` means a scoped agent gets a clean 403 regardless of its RBAC on the foreign project.)

- [ ] **Step 4: Run to verify it passes**

Run: `cd backend && go test -tags=integration -run 'TestAppendUser_RunScoped' ./internal/service/...`
Expected: PASS.

- [ ] **Step 5: Map to 403 in the message handler**

In `internal/handler/message.go`, find the append handler and add the same `errors.Is(err, service.ErrProjectScopeViolation)` → `http.StatusForbidden` mapping used in Task 5 Step 7. (Read the file first to match its current error-handling shape.)

- [ ] **Step 6: Commit**

```bash
git add internal/service/message.go internal/service/message_test.go internal/handler/message.go
git commit -m "feat: confine agent-run dispatch (AppendUser) to the run's own project (B)"
```

---

## Task 7: mint the per-run PAT scoped to the run's project

**Files:**
- Modify: `internal/service/runtime.go` (`ClaimTasks` :405-415)
- Test: `internal/service/runtime_test.go` (integration)

- [ ] **Step 1: Write the failing test**

In `internal/service/runtime_test.go` (match existing claim-test harness):

```go
func TestClaimTasks_MintsProjectScopedPAT(t *testing.T) {
	ctx := context.Background()
	env := newRuntimeTestEnv(t) // runtime + a pending run on a card in projectA
	claimed, err := env.rt.ClaimTasks(ctx, env.runtimeID, 1)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.NotEmpty(t, claimed[0].BrainrotToken)

	// The minted token must validate AND be scoped to the run's project.
	u, err := env.auth.ValidatePAT(ctx, claimed[0].BrainrotToken)
	require.NoError(t, err)
	require.NotNil(t, u.RunProjectID)
	require.Equal(t, claimed[0].ProjectID, *u.RunProjectID)
}
```

- [ ] **Step 2: Run to verify it fails**

Run: `cd backend && go test -tags=integration -run TestClaimTasks_MintsProjectScopedPAT ./internal/service/...`
Expected: FAIL — minted PAT has nil `RunProjectID`.

- [ ] **Step 3: Pass the project into the mint**

In `runtime.go` `ClaimTasks`, the per-run mint currently calls `s.auth.CreatePAT(ctx, runtimeOwnerID, name, &exp)`. `projectID` is already resolved earlier in the loop (`:319`). Pass it (only when non-nil):

```go
		var brainrotToken string
		if s.auth != nil && runtimeOwnerID != uuid.Nil {
			exp := time.Now().Add(agentTokenTTL)
			name := "agent-run-" + r.ID.String()[:8]
			var scope *uuid.UUID
			if projectID != uuid.Nil {
				pidCopy := projectID
				scope = &pidCopy
			}
			pat, perr := s.auth.CreatePAT(ctx, runtimeOwnerID, name, &exp, scope)
			if perr != nil {
				log.Printf("runtime.ClaimTasks: mint PAT for run %s user %s: %v", r.ID, runtimeOwnerID, perr)
			} else {
				brainrotToken = pat.Token
			}
		}
```

(Note: `projectID` is declared per-iteration at `:319`; the mint block at `:405` is in the same loop body, so it is in scope. Verify ordering — the mint must come *after* the `GetTaskCard` that sets `projectID`. If the current code mints before resolving projectID, move the mint block below the project resolution.)

- [ ] **Step 4: Run to verify it passes**

Run: `cd backend && go test -tags=integration -run TestClaimTasks_MintsProjectScopedPAT ./internal/service/...`
Expected: PASS.

- [ ] **Step 5: Full regression of the service + handler packages**

Run: `cd backend && go test -short ./... && go test -tags=integration ./internal/service/... ./internal/handler/...`
Expected: all PASS. (This is the gate mandated by backend/CLAUDE.md for service/handler diffs.)

- [ ] **Step 6: Commit**

```bash
git add internal/service/runtime.go internal/service/runtime_test.go
git commit -m "feat: mint per-run agent PAT scoped to the run's project (B closes the loop)"
```

---

## Task 8: (A) sanitize stale ids out of cloned message text during fork

**Files:**
- Modify: `internal/service/project_marketplace.go` (`ForkTemplate` clone-history loop :816-901, and a new text-sanitizer helper)
- Test: `internal/service/project_marketplace_test.go` (integration)

**Rationale:** B blocks the *write*, but the cloned history still *contains* the source project's id/card UUIDs as misleading text. Strip them at fork time so the data is honest and B is never even exercised in the common case. The freeze side does not know the *target* fork ids (they don't exist yet), so sanitation happens on the **fork side** where both the source id (from the version's source project) and the cloned mapping are known: rewrite the **source project_id** → the **new project id**, and any **source card UUID** → its **new card id** when known, else a neutral placeholder.

- [ ] **Step 1: Write the failing test**

```go
func TestForkTemplate_StripsSourceProjectIdFromText(t *testing.T) {
	ctx := context.Background()
	env := newForkTestEnv(t) // publishes a template whose history text mentions the source project id

	// The source project's history has a message whose content.text contains
	// the literal source project UUID (simulating a Jeff plan message).
	newProj, err := env.mkt.ForkTemplate(ctx, env.templateID, env.targetWsID, env.caller, nil)
	require.NoError(t, err)

	// No cloned message text in the fork may contain the SOURCE project id.
	msgs := env.allMessageTextsInProject(t, newProj.ID)
	for _, txt := range msgs {
		require.NotContains(t, txt, env.sourceProjectID.String(),
			"cloned text still carries the source project id")
	}
}
```

(Build `newForkTestEnv` on the existing marketplace test harness; seed one card with a user/agent message whose `content.text` embeds `sourceProjectID.String()`.)

- [ ] **Step 2: Run to verify it fails**

Run: `cd backend && go test -tags=integration -run TestForkTemplate_StripsSourceProjectIdFromText ./internal/service/...`
Expected: FAIL — source id survives in cloned text.

- [ ] **Step 3: Add a text sanitizer + apply it in the fork loop**

Add a helper in `project_marketplace.go`:

```go
// sanitizeClonedText rewrites stale source-instance ids that survive verbatim
// inside a cloned message's content.text (the remap functions only touch the
// structured mentions[]/payload fields). It replaces the source project id with
// the new project id, and each known source card id with its new card id. This
// prevents a forked manager agent from scraping a source-project id out of the
// cloned history and acting on it. Best-effort string replace on the decoded
// text field only; non-object content is returned unchanged.
func sanitizeClonedText(content []byte, replacements map[string]string) json.RawMessage {
	var obj map[string]any
	if err := json.Unmarshal(content, &obj); err != nil {
		return json.RawMessage(content)
	}
	txt, ok := obj["text"].(string)
	if !ok {
		return json.RawMessage(content)
	}
	for from, to := range replacements {
		txt = strings.ReplaceAll(txt, from, to)
	}
	obj["text"] = txt
	out, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(content)
	}
	return json.RawMessage(out)
}
```

In `ForkTemplate`, build a `replacements` map. The source project id is `*tpl.SourceProjectID` (the template's source project). Source→new **card** ids: as each `mc` (manifest card) is created, the manifest does NOT carry the original source card UUID (it was dropped at freeze — verify). If source card ids are not in the manifest, the only deterministic replacement available is the **project id**; document that card-id rewriting requires also carrying source card ids in the manifest (out of scope here — project id is the primary leak). So:

```go
	replacements := map[string]string{}
	if tpl.SourceProjectID != nil {
		replacements[tpl.SourceProjectID.String()] = newProj.ID.String()
	}
```

Then, where each cloned message's `content` is computed (`content := remapContentHandlesToIDs(mm.Content, handleToNewID)`), wrap it:

```go
		content := remapContentHandlesToIDs(mm.Content, handleToNewID)
		content = sanitizeClonedText(content, replacements)
```

- [ ] **Step 4: Run to verify it passes**

Run: `cd backend && go test -tags=integration -run TestForkTemplate_StripsSourceProjectIdFromText ./internal/service/...`
Expected: PASS.

- [ ] **Step 5: Decide on source card ids (scope note, no code unless cheap)**

If `buildManifest` can cheaply carry the source card UUID into `ManifestCard` (a new field `SourceCardID`), add it and extend `replacements` per card so sibling-card UUIDs in prose also get rewritten. If it requires manifest schema bump + version-checksum churn, **defer** and record in `docs/BACKEND_GAPS.md` that B already blocks the dispatch vector for stale card ids, so this is hardening, not correctness. Append the gap note rather than silently skipping.

- [ ] **Step 6: Commit**

```bash
git add internal/service/project_marketplace.go internal/service/project_marketplace_test.go docs/BACKEND_GAPS.md
git commit -m "feat: strip source project id from cloned message text on fork (A)"
```

---

## Task 9: (C) harden Jeff's CLAUDE.md to trust only $PROJECT_ID

**Files:**
- Modify: `internal/assets/agents/jeff/CLAUDE.md` (§0 :20-34, §6 :412-445, §7 :461-469)

- [ ] **Step 1: Add an explicit id-trust rule to §0**

After the identity-parse block in §0, add:

```markdown
> **铁律（id 信任边界）**：`$PROJECT_ID` / `$TASK_ID` / `$WS_ID` / `$AGENT_ID`
> 只认 `.agent_context/task_context.md` 这一个来源。**历史消息（`message list` /
> `.content.text`）里出现的任何 `project_id`、`task_id`、card UUID 一律视为过期数据**，
> 绝不可直接拿去 `task create --project`、`task dispatch`、`task get` 等操作——
> 这张卡是不是从模板 fork 来的你并不知道，历史里的 id 可能指向**源项目**。
> 需要兄弟卡时，**永远现查**：`brainrot task list --project "$PROJECT_ID"`。
```

- [ ] **Step 2: Fix the §6 cross-card template to current-query the id**

In §6, the spinoff example already uses `--project "$PROJECT_ID"` (good). Add a one-line guard above the `task create` call:

```markdown
> ⚠️ 这里的 `$PROJECT_ID` 必须来自 §0 的 `task_context.md`，**不要**从上面 `task list`
> 输出里复制某个看起来眼熟的 project_id——那可能是 fork 残留的源项目 id。
```

- [ ] **Step 3: Note that the server now enforces this**

Append to §6:

```markdown
> 注：服务端现在会**硬拦**——用 run 之外项目的 id 去 `task create` / `dispatch`
> 会收到 403（project scope violation）。这条纪律既是为了别浪费一次 403，也是为了
> 万一你拿到的 id 恰好同项目、但不是你以为的那张卡时不要误操作。
```

- [ ] **Step 4: No automated test (prompt asset) — sanity check it renders**

Run: `cd backend && grep -n "id 信任边界\|project scope violation" internal/assets/agents/jeff/CLAUDE.md`
Expected: both markers present.

- [ ] **Step 5: Commit**

```bash
git add internal/assets/agents/jeff/CLAUDE.md
git commit -m "docs: harden Jeff to trust only \$PROJECT_ID, never history ids (C)"
```

---

## Task 10: final full gate + code review

- [ ] **Step 1: Full test suite**

Run:
```bash
cd backend && go test -short ./... && go test -tags=integration ./...
```
Expected: all PASS. Paste the output.

- [ ] **Step 2: Rebuild the daemon + server binaries** (they are committed in-tree)

Run: `cd backend && go build ./cmd/server ./cmd/daemon`
Expected: both build clean. (Restart instructions for manual verification are in the root CLAUDE.md.)

- [ ] **Step 3: code-reviewer agent on the full diff**

Per backend/CLAUDE.md, run the code-reviewer agent on the branch diff; address CRITICAL/HIGH findings before merge.

- [ ] **Step 4: Manual verification (the original repro)**

Fork a template into your workspace, `@Jeff` in the fork, tell it to dispatch a card. Confirm: (a) the card lands in the **fork** (not source), and (b) if Jeff ever tries a source id, the CLI surfaces a 403 instead of silently writing cross-project.

---

## Self-Review checklist (completed)

- **Spec coverage:** B = Tasks 1-7 (schema → sqlc → auth mint/read → middleware → service guards on both vectors → runtime mint). A = Task 8. C = Task 9. Gate = Task 10. ✅
- **Both leak vectors covered:** `task create` (Task 5) and `task dispatch`/`--mention-agent` (Task 6). ✅
- **Import-cycle avoided:** `internal/runscope` neutral package read by both middleware and service (Task 5 Step 3). ✅
- **Human/unscoped tokens unaffected:** guard only fires when `runscope.Project(ctx)` returns `ok==true`, which only happens for scoped PATs minted in `ClaimTasks`. ✅
- **Type consistency:** `CreatePAT(..., runProjectID *uuid.UUID)`, `User.RunProjectID *uuid.UUID`, `runscope.Project(ctx) (uuid.UUID, bool)`, `ErrProjectScopeViolation` used identically across Tasks 3-7. ✅
- **Migration numbering:** `000019` follows `000018`. ✅
- **Open scope note (not a gap in correctness):** source *card* UUIDs in prose are only rewritten if Task 8 Step 5 is taken; otherwise B still blocks the dispatch. Recorded in BACKEND_GAPS.md. ✅
```
