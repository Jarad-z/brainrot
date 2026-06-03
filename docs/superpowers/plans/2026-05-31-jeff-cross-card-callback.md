# Jeff Cross-Card Callback Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** When a sub-card's agent run finishes, the server posts a structured callback into the project's auto-created "main card" (where a built-in Jeff manager agent lives) and wakes Jeff to aggregate — driven manually by a button or automatically per-card, with the callback carrying the run's status and the agent's last message as queryable data, not hand-assembled text.

**Architecture:** Approach B (first-class callback semantics). Each project gets exactly one auto-created `kind='main'` task_card holding a built-in per-project Jeff agent (`manager_agent_id`). A normal sub-card run reaching a terminal state triggers — server-side, inside `Run.Complete` — a lookup of that project's main card and a `role='system'` callback message + Jeff enqueue. Because the wake is a server event path (not an `@mention`), the loop that "@-mention = start a run" would create is structurally impossible. A `callback_depth` counter in message metadata is a belt-and-suspenders ceiling.

**Tech Stack:** Go 1.25.3 + sqlc + pgx + chi (backend); Postgres 17 (Docker, host port 5433); Next.js 15 / React 19 / TS + TanStack Query + Zustand + Vitest (frontend2 — the real backend-wired app, NOT `frontend/`).

---

## Pre-flight: read these before starting

- **Spec:** `backend/docs/superpowers/specs/2026-05-30-jeff-cross-card-callback-design.md` — §7 is the authoritative design; this plan implements it.
- **Backend conventions** (`backend/CLAUDE.md`): after editing `pkg/db/queries/*.sql` or `migrations/*.sql`, regenerate with sqlc (`sqlc generate`, config `sqlc.yaml`, output `pkg/db/generated` — never hand-edit generated files). Run `./scripts/migrate.sh up` before starting the server. Tests: `go test -short ./...`; integration `go test -tags=integration ./...` (needs Docker DB on 5433); **no `-race` on Windows**. Before every commit: run **code-reviewer** agent on the diff, then full test suite, then commit.
- **Frontend2 reality** (memory `project_frontend2_backend_wired`): `frontend2/` is the live app. Dark "codex" skin — use `components/ui/*` atoms (e.g. `Button`), never port `frontend/`'s light components. `frontend2` has **no test suite yet** — Task 11 bootstraps Vitest. Every visual change updates `frontend2/DESIGN.md`. ESLint is broken at config layer (`tsc --noEmit` is the real gate).
- **Worktree caution** (memory `feedback_worktree_absolute_paths`): edit only files under `D:\brainrot-workspace\backend\` and `D:\brainrot-workspace\frontend2\` — never `.worktrees/` or `frontend.wt/` siblings.

## File Structure (what each task creates/touches)

**Backend:**
- `backend/migrations/000018_task_card_callback.up.sql` / `.down.sql` — add `kind`, `manager_agent_id`, `auto_callback` columns + partial unique index (Task 1).
- `backend/pkg/db/queries/tasks.sql` — new queries: `GetMainCardByProject`, `SetTaskCardKindMain`, `SetAutoCallback`; extend `CreateTaskCard` is NOT needed (defaults cover it) (Task 2).
- `backend/internal/assets/agents/jeff/CLAUDE.md` + `backend/internal/assets/assets.go` — embedded Jeff template (Task 3).
- `backend/internal/service/project.go` — `Project.Create` becomes transactional: project + main card + Jeff agent + manager link (Task 4).
- `backend/internal/service/callback.go` (new) — `buildCallbackContent` + the callback trigger logic, called from `Run.Complete` (Tasks 6–8).
- `backend/internal/service/run.go` — `Run.Complete` calls the callback trigger on terminal state of a normal card (Task 8).
- `backend/internal/events/types.go` — add `TaskCallback` event constant (Task 7).
- `backend/internal/handler/task.go` + `cmd/server/router.go` — `POST /tasks/{task_id}/callback` (manual trigger) + extend PATCH to accept `auto_callback` (Task 9).
- `backend/docs/API.md` — document the new field + endpoint + event (Task 10).

**Frontend2:**
- `frontend2/lib/api/types.ts` — extend `TaskCard` + `PatchTaskInput` (Task 12).
- `frontend2/lib/api/tasks.ts` + `frontend2/hooks/useTaskCallback.ts` (new) — callback mutation (Task 12).
- `frontend2/lib/store/chat-ui.ts` — stash latest terminal run outcome per task (Task 13).
- `frontend2/lib/ws/handlers.ts` — `onRunCompleted` writes the outcome into the store (Task 13).
- `frontend2/components/chat/CallbackBanner.tsx` (new) + mount in `MessageList.tsx` — the two-button banner (Task 14).
- `frontend2/DESIGN.md` — document the banner (Task 14).
- `frontend2/vitest.config.ts` + `frontend2/vitest.setup.ts` (new) — test bootstrap (Task 11).

**Jeff prompt:**
- `examples/agents/jeff/CLAUDE.md` — add cross-card callback inbound handling; this is also the source copied into the embedded asset (Task 5).

---

## Task 1: Migration — task_card callback columns

**Files:**
- Create: `backend/migrations/000018_task_card_callback.up.sql`
- Create: `backend/migrations/000018_task_card_callback.down.sql`

Latest existing migration is `000017_*`, so `000018` is next. The `agent` table is created in `000003` and `task_card` in `000004`, so a FK from `task_card.manager_agent_id` → `agent(id)` is valid here.

- [ ] **Step 1: Write the up migration**

Create `backend/migrations/000018_task_card_callback.up.sql`:

```sql
-- task_card gains: kind (main vs normal), the manager agent living in a main card,
-- and a per-card auto-callback toggle. A partial unique index guarantees at most
-- one main card per project.
ALTER TABLE task_card
    ADD COLUMN kind TEXT NOT NULL DEFAULT 'normal'
        CHECK (kind IN ('main','normal'));

ALTER TABLE task_card
    ADD COLUMN manager_agent_id UUID REFERENCES agent(id) ON DELETE SET NULL;

ALTER TABLE task_card
    ADD COLUMN auto_callback BOOLEAN NOT NULL DEFAULT false;

CREATE UNIQUE INDEX idx_task_card_main_per_project
    ON task_card(project_id) WHERE kind = 'main';
```

- [ ] **Step 2: Write the down migration**

Create `backend/migrations/000018_task_card_callback.down.sql`:

```sql
DROP INDEX IF EXISTS idx_task_card_main_per_project;
ALTER TABLE task_card DROP COLUMN IF EXISTS auto_callback;
ALTER TABLE task_card DROP COLUMN IF EXISTS manager_agent_id;
ALTER TABLE task_card DROP COLUMN IF EXISTS kind;
```

- [ ] **Step 3: Apply the migration**

Run: `cd backend && ./scripts/migrate.sh up`
Expected: migration `000018` applies cleanly. Then verify:

Run: `docker exec backend-postgres-1 psql -U brainrot -d brainrot -c "\d task_card"`
Expected: output lists `kind`, `manager_agent_id`, `auto_callback` columns and `idx_task_card_main_per_project`.

- [ ] **Step 4: Verify down/up round-trips**

Run: `cd backend && ./scripts/migrate.sh down 1 && ./scripts/migrate.sh up`
Expected: no errors. (Confirms the down migration is correct.)

- [ ] **Step 5: Commit**

```bash
cd backend && git add migrations/000018_task_card_callback.up.sql migrations/000018_task_card_callback.down.sql
git commit -m "feat: add task_card kind/manager_agent_id/auto_callback columns"
```

---

## Task 2: sqlc queries for main card lookup + setters

**Files:**
- Modify: `backend/pkg/db/queries/tasks.sql` (add queries at end)
- Regenerate: `backend/pkg/db/generated/tasks.sql.go` (via sqlc, do not hand-edit)

`CreateTaskCard` does not need changing — the new columns have DB defaults, so existing inserts produce `kind='normal'`, `manager_agent_id=NULL`, `auto_callback=false`.

- [ ] **Step 1: Add the queries**

Append to `backend/pkg/db/queries/tasks.sql`:

```sql
-- name: GetMainCardByProject :one
SELECT * FROM task_card
 WHERE project_id = $1 AND kind = 'main'
 LIMIT 1;

-- name: CreateMainCard :one
INSERT INTO task_card (project_id, title, summary, sort_order, created_by, kind)
VALUES ($1, $2, $3, $4, $5, 'main') RETURNING *;

-- name: SetMainCardManager :one
UPDATE task_card
   SET manager_agent_id = $2, updated_at = now()
 WHERE id = $1 RETURNING *;

-- name: SetTaskAutoCallback :exec
UPDATE task_card
   SET auto_callback = $2, updated_at = now()
 WHERE id = $1;
```

- [ ] **Step 2: Regenerate sqlc**

Run: `cd backend && sqlc generate`
Expected: no errors; `pkg/db/generated/tasks.sql.go` now contains `GetMainCardByProject`, `CreateMainCard`, `SetMainCardManager`, `SetTaskAutoCallback`. The `TaskCard` model struct gains `Kind string`, `ManagerAgentID *uuid.UUID`, `AutoCallback bool` fields.

- [ ] **Step 3: Verify it compiles**

Run: `cd backend && go build ./...`
Expected: builds clean.

- [ ] **Step 4: Commit**

```bash
cd backend && git add pkg/db/queries/tasks.sql pkg/db/generated/
git commit -m "feat: add sqlc queries for main card lookup and callback toggle"
```

---

## Task 3: Embed the built-in Jeff template

**Files:**
- Create: `backend/internal/assets/agents/jeff/CLAUDE.md` (copy of the Jeff template)
- Create: `backend/internal/assets/assets.go`
- Test: `backend/internal/assets/assets_test.go`

Go `embed` only works inside the module tree, and `examples/agents/jeff/CLAUDE.md` is outside `backend/`. So we keep a copy under `backend/internal/assets/`. Task 5 updates the canonical `examples/` copy; the build step in Task 5 re-syncs this embedded copy.

- [ ] **Step 1: Copy the Jeff template into the asset dir**

Run (from repo root):
```bash
mkdir -p backend/internal/assets/agents/jeff
cp examples/agents/jeff/CLAUDE.md backend/internal/assets/agents/jeff/CLAUDE.md
```
Expected: file exists at `backend/internal/assets/agents/jeff/CLAUDE.md`.

- [ ] **Step 2: Write the embed accessor**

Create `backend/internal/assets/assets.go`:

```go
// Package assets embeds built-in templates compiled into the server binary.
package assets

import (
	_ "embed"
)

//go:embed agents/jeff/CLAUDE.md
var jeffInstructions string

// JeffInstructions returns the built-in Jeff manager agent's CLAUDE.md
// instructions, embedded at build time. Used by Project.Create to provision
// a per-project Jeff agent.
func JeffInstructions() string {
	return jeffInstructions
}
```

- [ ] **Step 3: Write the failing test**

Create `backend/internal/assets/assets_test.go`:

```go
package assets

import (
	"strings"
	"testing"
)

func TestJeffInstructionsEmbedded(t *testing.T) {
	got := JeffInstructions()
	if len(got) == 0 {
		t.Fatal("JeffInstructions() is empty; embed failed")
	}
	if !strings.Contains(got, "Jeff") {
		t.Errorf("JeffInstructions() missing 'Jeff' marker; got first 80 chars: %q", got[:min(80, len(got))])
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
```

- [ ] **Step 4: Run the test**

Run: `cd backend && go test ./internal/assets/...`
Expected: PASS (the copied CLAUDE.md contains "Jeff").

- [ ] **Step 5: Commit**

```bash
cd backend && git add internal/assets/
git commit -m "feat: embed built-in Jeff agent template into server binary"
```

---

## Task 4: Project.Create auto-creates main card + Jeff (transactional)

**Files:**
- Modify: `backend/internal/service/project.go` (the `Create` method)
- Test: `backend/internal/service/project_callback_test.go` (new)

Current `Project.Create` (project.go:21-28) is a single `CreateProject` call. Rewrite it transactionally following the `Workspace.Create` pattern (workspace.go:42-66): `tx := s.pool.Begin` → `qtx := s.q.WithTx(tx)` → multiple inserts → `tx.Commit`. The service needs the pool and the agent-id-generation pattern from agent creation (agent.go:277+).

**Important constraints from exploration:**
- `Agent` requires `WorkspaceID`, `Handle` (unique per workspace), `Name`, `Instructions` (≤32KB), and JSON columns must be valid JSON (`[]byte("{}")` / `[]byte("[]")`), `RuntimeID *uuid.UUID` may be nil.
- A built-in Jeff's `RuntimeID` is nullable (agents are nullable-runtime since migration 000015). SHIPPED: `Project.Create` binds Jeff to the creator's active runtime when one exists (`GetActiveRuntimeForUser`), so the cross-card callback can wake it; it stays `nil` (unbound, message-only callbacks) when the creator has no active runtime at create time.
- Handle uniqueness is per workspace `(workspace_id, handle)`. Multiple projects in one workspace each create a Jeff → handle collision. So the Jeff handle must be **unique per project**, e.g. `jeff-<short-project-suffix>`. Use the project id's first 8 hex chars: `"jeff-" + projID.String()[:8]`.

- [ ] **Step 1: Confirm the Project service struct (already has a pool)**

Verified during planning: `Project` (project.go:11) already holds `pool *pgxpool.Pool`, `q *dbgen.Queries`, and `ws *Workspace`; constructor is `NewProject(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace)` (project.go:17). So `s.pool`, `s.q`, `s.q.WithTx(tx)` are all already available — **no constructor change needed**. Just confirm by reading the struct, then proceed.

- [ ] **Step 2: Write the failing test**

Create `backend/internal/service/project_callback_test.go`:

```go
//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestProjectCreate_ProvisionsMainCardAndJeff(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "o@m", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "wm")
	require.NoError(t, err)

	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)

	// A main card must exist for this project.
	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)
	require.Equal(t, "main", main.Kind)
	require.NotNil(t, main.ManagerAgentID, "main card must reference a Jeff agent")

	// The referenced agent must exist, be in this workspace, and be a Jeff.
	jeff, err := q.GetAgent(ctx, *main.ManagerAgentID)
	require.NoError(t, err)
	require.Equal(t, w.ID, jeff.WorkspaceID)
	require.Contains(t, jeff.Handle, "jeff")
	require.NotEmpty(t, jeff.Instructions)
}
```

- [ ] **Step 3: Run the test to verify it fails**

Run: `cd backend && go test -tags=integration -run TestProjectCreate_ProvisionsMainCardAndJeff ./internal/service/...`
Expected: FAIL (no main card created yet; `GetMainCardByProject` returns no rows).

- [ ] **Step 4: Rewrite Project.Create transactionally**

Replace the `Create` method body in `backend/internal/service/project.go`. Add imports: `errors`, `github.com/zhangtema/brainrot/internal/assets`, `github.com/jackc/pgx/v5/pgtype` (if not present), and ensure `dbgen` alias matches the file. Use this implementation:

```go
func (s *Project) Create(ctx context.Context, caller, wsID uuid.UUID, name, desc string) (dbgen.Project, error) {
	if err := s.ws.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Project{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.Project{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	proj, err := qtx.CreateProject(ctx, dbgen.CreateProjectParams{
		WorkspaceID: wsID, Name: name, Description: desc, CreatedBy: caller,
	})
	if err != nil {
		return dbgen.Project{}, err
	}

	// Built-in per-project Jeff. SHIPPED: bound to the creator's active runtime
	// when one exists (so the cross-card callback can actually wake Jeff); stays
	// unbound — RuntimeID=nil — when the creator has no active runtime, in which
	// case callbacks degrade to message-only. See the runtime lookup
	// (GetActiveRuntimeForUser) just above this CreateAgent call in project.go.
	// SHIPPED (WIP model-pin): Model is pinned to the full CLI model id
	// "claude-opus-4-7" (matching API.md / seed_qa.sql convention), not left NULL.
	jeff, err := qtx.CreateAgent(ctx, dbgen.CreateAgentParams{
		WorkspaceID:  wsID,
		RuntimeID:    jeffRuntimeID, // creator's active runtime, or nil → unbound
		Handle:       "jeff-" + proj.ID.String()[:8],
		Name:         "Jeff",
		AvatarUrl:    pgtype.Text{},
		Description:  "Built-in project manager (coordinates cross-card work).",
		Instructions: assets.JeffInstructions(),
		Model:        pgtype.Text{String: "claude-opus-4-7", Valid: true},
		CustomEnv:    []byte("{}"),
		CustomArgs:   []byte("[]"),
		McpConfig:    []byte("{}"),
		Skills:       []byte("[]"),
		PluginName:   pgtype.Text{},
		Commands:     []byte("[]"),
		Subagents:    []byte("[]"),
		Hooks:        []byte("{}"),
	})
	if err != nil {
		return dbgen.Project{}, err
	}

	main, err := qtx.CreateMainCard(ctx, dbgen.CreateMainCardParams{
		ProjectID: proj.ID,
		Title:     name + " · 总管",
		Summary:   "Jeff 协调本 project 跨卡工作的主卡。",
		SortOrder: 0,
		CreatedBy: caller,
	})
	if err != nil {
		return dbgen.Project{}, err
	}

	if _, err := qtx.SetMainCardManager(ctx, dbgen.SetMainCardManagerParams{
		ID: main.ID, ManagerAgentID: &jeff.ID,
	}); err != nil {
		return dbgen.Project{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return dbgen.Project{}, err
	}
	return proj, nil
}
```

Note: confirm the actual field name sqlc generated for `SetMainCardManagerParams` (`ID` + `ManagerAgentID`) and `CreateMainCardParams` against the regenerated `tasks.sql.go` from Task 2; adjust if sqlc named them differently.

- [ ] **Step 5: Run the test to verify it passes**

Run: `cd backend && go test -tags=integration -run TestProjectCreate_ProvisionsMainCardAndJeff ./internal/service/...`
Expected: PASS.

- [ ] **Step 6: Run the broader service suite for regressions**

Run: `cd backend && go test -short ./internal/service/... && go test -tags=integration ./internal/service/...`
Expected: PASS (existing project/task/message tests still green; `Project.Create` signature unchanged).

- [ ] **Step 7: Commit**

```bash
cd backend && git add internal/service/project.go internal/service/project_callback_test.go
git commit -m "feat: auto-provision main card + built-in Jeff on project create"
```

---

## Task 5: Update the canonical Jeff CLAUDE.md with cross-card callback handling

**Files:**
- Modify: `examples/agents/jeff/CLAUDE.md` (add a new section + patch §1, §5.4, §4.2)
- Re-sync: `backend/internal/assets/agents/jeff/CLAUDE.md` (copy after editing)

The callback message arrives as `role='system'` (Task 6) with a parseable first-line header, so Jeff identifies it structurally, not by author. Add handling that branches BEFORE the existing §1 user/agent routing.

- [ ] **Step 1: Add the cross-card callback section**

Insert a new section into `examples/agents/jeff/CLAUDE.md` after §1 (the routing section). Add:

````markdown
## 1.5 跨卡回调入站（最优先分流）

跨卡场景下，子卡的活做完后，**服务端**会往你这张 main 卡 append 一条
`role == "system"` 的回调消息，正文第一行是可解析 header：

```
BRAINROT_CALLBACK v=1 status=<done|failed|canceled> child_card=<uuid> run_id=<uuid> depth=<n>
```

header 之下是该子卡 agent 的**最后一段话**（done 时）或状态说明（failed/canceled 时）。

**分流必须最先查这个**——在 §1 任何 `last_role` 判断之前：

```bash
first_line=$(echo "$last" | jq -r '.content.text // .content.body // ""' | head -1)
if echo "$first_line" | grep -q '^BRAINROT_CALLBACK '; then
  # 进入回调聚合，不要走 §2 澄清 / §3 派活
  status=$(echo "$first_line" | sed -n 's/.* status=\([a-z]*\).*/\1/p')
  child=$(echo  "$first_line" | sed -n 's/.* child_card=\([0-9a-f-]*\).*/\1/p')
fi
```

按 `status` 三态处理（对齐 §5.2）：

- `done` → 把这段结论纳入聚合；若还有别的子卡没回来，记下、暂不终结汇报。
- `failed` → 贴出正文里的失败说明，向用户报告并建议下一步，**不要**自动重派。
- `canceled` → 确认是否人工中断，半成品不当成结果引用。

**铁律（叠加 §4.3）**：回调聚合时**绝不 @ 回子卡 agent**，也不要在正文写 `@`。
你是被服务端事件唤醒的，不是被 @ 唤醒的——回 @ 会重新起一个 run，破坏防环。

**多子卡 fan-in**：你派活到多张子卡时，在本 main 卡记下派出的子卡集合
（你自己的计划消息里列出）。每次回调唤醒只处理本次新到的那张（按 `child_card`
去重），等记录的子卡全部回来再发一次合并汇报；未齐时可发「已收到 N/M」的过程说明
（不带 @）。
````

- [ ] **Step 2: Patch §5.4 (don't silently exit on callback)**

Find §5.4 in `examples/agents/jeff/CLAUDE.md` (the "子 agent 回 @ 你了怎么办 → 默认沉默退出" section). Add an explicit exception at its top:

```markdown
**例外**：若最新消息是 §1.5 的 `BRAINROT_CALLBACK` 系统回调，**不要**沉默退出——
走 §1.5 的回调聚合。沉默退出只针对子 agent 主动 @ 你的普通消息。
```

- [ ] **Step 3: Patch the cross-card dispatch template (§4.2 / §6)**

Find §4.2's dispatch body template (the "完事后直接回这张卡汇报，不要 @ 我——我会轮询你的 run 状态" text). Add a note that this verbatim text is **same-card only**, and for cross-card dispatch the sub-card returns via the server callback (no "我会轮询" promise, since `poll_children` can't see other cards):

```markdown
> ⚠️ 上面「不要 @ 我，我会轮询」**仅用于同卡派活**。跨卡派活（活在别的卡）时，
> 子卡完成由**服务端自动回调**回到本 main 卡（见 §1.5），你不轮询外卡。跨卡派活
> 正文不要写「我会轮询」。
```

- [ ] **Step 4: Re-sync the embedded copy**

Run (from repo root):
```bash
cp examples/agents/jeff/CLAUDE.md backend/internal/assets/agents/jeff/CLAUDE.md
```

- [ ] **Step 5: Verify the embed test still passes**

Run: `cd backend && go test ./internal/assets/...`
Expected: PASS (still contains "Jeff"; now also the callback section).

- [ ] **Step 6: Commit**

```bash
cd backend && git add internal/assets/agents/jeff/CLAUDE.md
git add ../examples/agents/jeff/CLAUDE.md
git commit -m "feat: teach Jeff cross-card callback inbound handling"
```

(If `examples/` is outside the backend git repo, commit it separately from its own root — confirm with `git -C .. status`.)

---

## Task 6: Callback content builder (pure function, unit-tested)

**Files:**
- Create: `backend/internal/service/callback.go`
- Test: `backend/internal/service/callback_test.go`

The callback message `content` is built server-side from queryable data. Start with the pure content-builder (no DB) so it's unit-testable with `-short`. Keep the header format identical to what Jeff's §1.5 parses.

- [ ] **Step 1: Write the failing test**

Create `backend/internal/service/callback_test.go`:

```go
package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestBuildCallbackContent_DoneHeaderAndBody(t *testing.T) {
	child := uuid.New()
	run := uuid.New()
	c := buildCallbackContent(callbackInput{
		Status:      "done",
		ChildCardID: child,
		RunID:       run,
		Depth:       1,
		ChildTitle:  "Login polish",
		LastText:    "Branch polish/login ready; screenshots attached.",
		ErrText:     "",
		DeepLink:    "/w/x/p/y/t/" + child.String(),
	})
	text, _ := c["text"].(string)
	lines := strings.SplitN(text, "\n", 2)
	header := lines[0]
	if !strings.HasPrefix(header, "BRAINROT_CALLBACK v=1 ") {
		t.Fatalf("bad header: %q", header)
	}
	for _, want := range []string{"status=done", "child_card=" + child.String(), "run_id=" + run.String(), "depth=1"} {
		if !strings.Contains(header, want) {
			t.Errorf("header missing %q; got %q", want, header)
		}
	}
	if !strings.Contains(text, "Login polish ready") && !strings.Contains(text, "polish/login ready") {
		t.Errorf("body missing last text; got %q", text)
	}
	if c["callback_depth"] != 1 {
		t.Errorf("metadata depth not carried: %v", c["callback_depth"])
	}
}

func TestBuildCallbackContent_FailedUsesError(t *testing.T) {
	c := buildCallbackContent(callbackInput{
		Status:      "failed",
		ChildCardID: uuid.New(),
		RunID:       uuid.New(),
		Depth:       1,
		LastText:    "irrelevant pre-error chatter",
		ErrText:     "tool exited 1: boom",
	})
	text, _ := c["text"].(string)
	if !strings.Contains(text, "tool exited 1: boom") {
		t.Errorf("failed body must surface error; got %q", text)
	}
}

func TestBuildCallbackContent_CanceledDeRatesBody(t *testing.T) {
	c := buildCallbackContent(callbackInput{
		Status:      "canceled",
		ChildCardID: uuid.New(),
		RunID:       uuid.New(),
		Depth:       1,
		LastText:    "half a sen",
	})
	text, _ := c["text"].(string)
	if !strings.Contains(text, "canceled") || !strings.Contains(text, "仅供参考") {
		t.Errorf("canceled body must mark partial; got %q", text)
	}
}
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd backend && go test -short -run TestBuildCallbackContent ./internal/service/...`
Expected: FAIL (`buildCallbackContent`/`callbackInput` undefined).

- [ ] **Step 3: Implement the builder**

Create `backend/internal/service/callback.go`:

```go
package service

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// callbackInput is the queryable data assembled server-side for a cross-card
// callback message. Status comes from the run's terminal state; LastText is the
// sub-card agent's last assistant_text (done) or empty otherwise; ErrText is the
// run's error (failed).
type callbackInput struct {
	Status      string // done|failed|canceled
	ChildCardID uuid.UUID
	RunID       uuid.UUID
	Depth       int
	ChildTitle  string
	LastText    string
	ErrText     string
	DeepLink    string
}

// buildCallbackContent returns the JSONB content map for a role='system'
// callback message. The first line is a machine-parseable header (Jeff §1.5
// greps it); the rest is human/agent-readable body shaped by status.
func buildCallbackContent(in callbackInput) map[string]any {
	header := fmt.Sprintf(
		"BRAINROT_CALLBACK v=1 status=%s child_card=%s run_id=%s depth=%d",
		in.Status, in.ChildCardID, in.RunID, in.Depth,
	)

	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n\n")
	title := in.ChildTitle
	if title == "" {
		title = in.ChildCardID.String()
	}
	switch in.Status {
	case "done":
		b.WriteString(fmt.Sprintf("子卡「%s」已完成。最终结论：\n", title))
		if in.LastText != "" {
			b.WriteString(in.LastText)
		} else {
			b.WriteString("（该 run 无文字结论）")
		}
	case "failed":
		b.WriteString(fmt.Sprintf("子卡「%s」失败，原因如下：\n", title))
		if in.ErrText != "" {
			b.WriteString(in.ErrText)
		} else {
			b.WriteString("（无错误详情）")
		}
	case "canceled":
		b.WriteString(fmt.Sprintf("子卡「%s」被人工中断（canceled），产出可能只做了一半，下方文本仅供参考，不作为结论：\n", title))
		if in.LastText != "" {
			b.WriteString(in.LastText)
		}
	}
	if in.DeepLink != "" {
		b.WriteString("\n\n查看子卡：")
		b.WriteString(in.DeepLink)
	}

	return map[string]any{
		"text":           b.String(),
		"callback":       true,
		"callback_depth": in.Depth,
		"child_card_id":  in.ChildCardID.String(),
		"run_id":         in.RunID.String(),
		"status":         in.Status,
	}
}
```

- [ ] **Step 4: Run it to verify it passes**

Run: `cd backend && go test -short -run TestBuildCallbackContent ./internal/service/...`
Expected: PASS. (Note: the first test's body assertion checks for substrings of `LastText`; the implementation writes `LastText` verbatim so `"polish/login ready"` will match.)

- [ ] **Step 5: Commit**

```bash
cd backend && git add internal/service/callback.go internal/service/callback_test.go
git commit -m "feat: add cross-card callback content builder"
```

---

## Task 7: Add the task.callback event constant

**Files:**
- Modify: `backend/internal/events/types.go`

- [ ] **Step 1: Add the constant**

In `backend/internal/events/types.go`, add `TaskCallback` to the first const block (alongside `RunCompleted`):

```go
	RunCompleted      = "run.completed"
	TaskCallback      = "task.callback"
```

- [ ] **Step 2: Verify it compiles**

Run: `cd backend && go build ./...`
Expected: builds clean.

- [ ] **Step 3: Commit**

```bash
cd backend && git add internal/events/types.go
git commit -m "feat: add task.callback event constant"
```

---

## Task 8: Wire the callback trigger into Run.Complete

**Files:**
- Modify: `backend/internal/service/run.go` (add a method + call it from `Complete`)
- Test: `backend/internal/service/callback_trigger_test.go` (new, integration)

When a `kind='normal'` card's run reaches a terminal state, look up the project's main card; if it exists and has a manager, append a `role='system'` callback message to the main card and (optionally — see §7.4) enqueue the Jeff run. For this milestone, **auto-callback is gated on the card's `auto_callback` flag**; the manual button (Task 9) hits the same code path with an explicit trigger. The depth ceiling prevents runaway chains.

We need the run's project + the sub-card's last assistant_text + the card title. Add helper queries first.

- [ ] **Step 1: Add supporting queries**

Append to `backend/pkg/db/queries/tasks.sql`:

```sql
-- name: GetProjectIDForCard :one
SELECT project_id FROM task_card WHERE id = $1;
```

Append to `backend/pkg/db/queries/messages.sql`:

```sql
-- name: GetLastAssistantTextForRun :one
SELECT content FROM message
 WHERE task_run_id = $1 AND role = 'agent'
 ORDER BY seq DESC NULLS LAST, created_at DESC
 LIMIT 1;
```

Regenerate: `cd backend && sqlc generate` → expect `GetProjectIDForCard` and `GetLastAssistantTextForRun` in generated code. `go build ./...` clean.

- [ ] **Step 2: Write the failing integration test**

Create `backend/internal/service/callback_trigger_test.go`:

```go
//go:build integration

package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestRunComplete_AutoCallbackPostsSystemMessageToMainCard(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	runS := service.NewRun(pool, q) // bus stays nil for this assert; set via .WithBus(b) in prod
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wm")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")          // auto-creates main card + Jeff
	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)

	// A normal sub-card with auto_callback on.
	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)
	require.NoError(t, q.SetTaskAutoCallback(ctx, dbgen.SetTaskAutoCallbackParams{ID: sub.ID, AutoCallback: true}))

	// Enqueue a run on the sub-card and give it an agent message + finish it done.
	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	runID := runs[0].RunID
	_, err = runS.AppendAgentMessage(ctx, runID, 1, map[string]any{"type": "assistant_text", "text": "all done, branch ready"})
	require.NoError(t, err)

	require.NoError(t, runS.Complete(ctx, runID, "done", "", ""))

	// Assert: a system callback message landed on the MAIN card.
	msgs, err := q.ListMessagesByCard(ctx, main.ID)
	require.NoError(t, err)
	found := false
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(string(m.Content), "BRAINROT_CALLBACK") {
			found = true
		}
	}
	require.True(t, found, "expected a BRAINROT_CALLBACK system message on the main card")
}
```

Note: confirm the actual list-messages query name (`ListMessagesByCard` vs `ListTaskMessages`) against `pkg/db/queries/messages.sql`; adjust the call. Confirm `NewRun` signature (pool, q, bus) against `run.go`.

- [ ] **Step 3: Run it to verify it fails**

Run: `cd backend && go test -tags=integration -run TestRunComplete_AutoCallback ./internal/service/...`
Expected: FAIL (no callback message posted yet).

- [ ] **Step 4: Implement the trigger method**

In `backend/internal/service/callback.go`, add (this file already has `package service`):

```go
import additions at top of callback.go:
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
```

Add the method to `callback.go`:

```go
const maxCallbackDepth = 3

// triggerCrossCardCallback posts a role='system' callback message to the
// project's main card after a normal sub-card run reaches a terminal state.
// It is a no-op when: the card is itself a main card, no main card exists
// (e.g. legacy projects created before migration 000018), or the depth ceiling
// is hit. Errors are swallowed (logged by caller context) — a callback failure
// must never fail the run completion.
func (s *Run) triggerCrossCardCallback(ctx context.Context, run dbgen.AgentTaskQueue, status string, depth int) {
	if depth > maxCallbackDepth {
		return
	}
	// The card this run belongs to.
	card, err := s.q.GetTaskCard(ctx, run.TaskCardID)
	if err != nil {
		return
	}
	if card.Kind == "main" {
		return // main card completions never callback (no self-loop)
	}
	main, err := s.q.GetMainCardByProject(ctx, card.ProjectID)
	if err != nil {
		return // legacy project with no main card → no callback
	}
	if main.ManagerAgentID == nil {
		return
	}

	lastText := ""
	if status == "done" {
		if raw, err := s.q.GetLastAssistantTextForRun(ctx, &run.ID); err == nil {
			var c struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(raw, &c)
			lastText = c.Text
		}
	}
	errText := ""
	if status == "failed" {
		if run.Error.Valid {
			errText = run.Error.String
		}
	}

	content := buildCallbackContent(callbackInput{
		Status:      status,
		ChildCardID: card.ID,
		RunID:       run.ID,
		Depth:       depth + 1,
		ChildTitle:  card.Title,
		LastText:    lastText,
		ErrText:     errText,
	})
	cb, _ := json.Marshal(content)

	if _, err := s.q.InsertSystemMessage(ctx, dbgen.InsertSystemMessageParams{
		TaskCardID: main.ID,
		Content:    cb,
	}); err != nil {
		return
	}

	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.TaskCallback, Scope: "task", ID: main.ID,
			Payload: map[string]any{
				"child_card_id": card.ID, "run_id": run.ID, "status": status,
			},
		})
	}
	// SHIPPED: waking Jeff (enqueue a run on main.ManagerAgentID) is now wired —
	// see `wakeManagerAgent` in callback.go, called here after the system message
	// is inserted. Project.Create binds the per-project Jeff to the creator's
	// active runtime when one exists (run-scoped wake); when Jeff is unbound the
	// path degrades to "append message only, no wake" (no error). The original
	// plan deferred this enqueue wiring (spec §7.2 decision point); it landed in
	// the same milestone, so the enqueue call replaces this deferral note.
}
```

Add `"github.com/zhangtema/brainrot/internal/events"` to callback.go imports if not already pulled in by the package.

- [ ] **Step 5: Call it from Run.Complete**

In `backend/internal/service/run.go`, inside `Complete`, after the `s.bus.Publish(RunCompleted...)` block and the `if status == "done" { s.promoteQueued... }`, add the callback trigger. Read the card's `auto_callback` to gate auto-fire (manual trigger in Task 9 calls `triggerCrossCardCallback` directly):

```go
	if status == "done" {
		s.promoteQueued(ctx, run)
	}
	// Auto-callback: if this card is flagged, fire the cross-card callback.
	if card, err := s.q.GetTaskCard(ctx, run.TaskCardID); err == nil && card.AutoCallback && card.Kind == "normal" {
		s.triggerCrossCardCallback(ctx, run, status, 0)
	}
	return nil
```

(The `card.Kind == "normal"` and the inner main-card guard are redundant-but-cheap defense.)

- [ ] **Step 6: Run the test to verify it passes**

Run: `cd backend && go test -tags=integration -run TestRunComplete_AutoCallback ./internal/service/...`
Expected: PASS.

- [ ] **Step 7: Run the full service suite**

Run: `cd backend && go test -short ./... && go test -tags=integration ./internal/service/...`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
cd backend && git add internal/service/callback.go internal/service/callback_trigger_test.go internal/service/run.go pkg/db/queries/tasks.sql pkg/db/queries/messages.sql pkg/db/generated/
git commit -m "feat: post cross-card callback to main card on sub-card run completion"
```

---

## Task 9: HTTP — manual callback endpoint + auto_callback PATCH

**Files:**
- Modify: `backend/internal/handler/task.go` (add `Callback` handler; extend PATCH)
- Modify: `backend/cmd/server/router.go` (register route)
- Modify: `backend/internal/service/run.go` or a service method exposing manual callback
- Test: `backend/internal/handler/task_callback_test.go` (new, integration) — optional if handler tests exist; otherwise assert via service test

First add a public service entrypoint for the manual button (the trigger method is unexported). Manual callback looks up the latest terminal run for the card and fires the callback at depth 0.

- [ ] **Step 1: Add a public manual-callback service method**

In `backend/internal/service/callback.go`, add:

```go
// FireManualCallback is the entrypoint for the "回调 Jeff" button. It finds the
// latest terminal run on the card and posts the cross-card callback. RBAC is the
// caller's responsibility (handler checks workspace membership).
func (s *Run) FireManualCallback(ctx context.Context, cardID uuid.UUID) error {
	run, err := s.q.GetLatestTerminalRunForCard(ctx, cardID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("no completed run on this card")
		}
		return err
	}
	s.triggerCrossCardCallback(ctx, run, run.Status, 0)
	return nil
}
```

Add `"errors"` to imports. Add the supporting query to `backend/pkg/db/queries/queue.sql`:

```sql
-- name: GetLatestTerminalRunForCard :one
SELECT * FROM agent_task_queue
 WHERE task_card_id = $1 AND status IN ('done','failed','canceled')
 ORDER BY finished_at DESC NULLS LAST
 LIMIT 1;
```

Regenerate: `cd backend && sqlc generate && go build ./...`.

- [ ] **Step 2: Add the HTTP handler**

In `backend/internal/handler/task.go`, add a `Callback` handler (mirror the existing handler style — parse `task_id`, get caller via `middleware.MustUserID`, the service enforces/needs RBAC; if task handlers already do a workspace-membership check, follow it):

```go
func (h *TaskHandler) Callback(w http.ResponseWriter, r *http.Request) {
	taskID, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	if err := h.RunSvc.FireManualCallback(r.Context(), taskID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

Confirm the handler struct field for the Run service (e.g. `h.RunSvc`) — check how `TaskHandler` is constructed in `cmd/server/`. If the task handler doesn't currently hold the Run service, add it to the struct + constructor + wiring.

- [ ] **Step 3: Extend PATCH to accept auto_callback**

Find the task PATCH handler + its request struct (`patchTaskReq`) in `backend/internal/handler/task.go`. Add an `AutoCallback *bool` field; when non-nil, call `SetTaskAutoCallback`. Mirror the existing COALESCE-style partial update:

```go
type patchTaskReq struct {
	Status       *string `json:"status"`
	Title        *string `json:"title"`
	Summary      *string `json:"summary"`
	AutoCallback *bool   `json:"auto_callback"`
}
```

In the handler body, after the existing title/summary/status update, add:

```go
	if req.AutoCallback != nil {
		if err := h.Q.SetTaskAutoCallback(r.Context(), dbgen.SetTaskAutoCallbackParams{
			ID: taskID, AutoCallback: *req.AutoCallback,
		}); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
```

Confirm `h.Q` (the generated `*dbgen.Queries`) is reachable on the handler; if not, route through the service layer instead.

- [ ] **Step 4: Register the route**

In `backend/cmd/server/router.go`, near the other `/tasks/{task_id}/...` routes, add:

```go
r.Post("/tasks/{task_id}/callback", th.Callback)
```

- [ ] **Step 5: Build + integration test the endpoint**

Run: `cd backend && go build ./... && go test -tags=integration -run 'TestRunComplete_AutoCallback|TestProjectCreate' ./internal/service/...`
Expected: PASS (no regressions). If you add a handler-level test, run it too. At minimum, manually verify the route is registered:

Run: `cd backend && go vet ./...`
Expected: clean.

- [ ] **Step 6: Commit**

```bash
cd backend && git add internal/handler/task.go cmd/server/router.go internal/service/callback.go pkg/db/queries/queue.sql pkg/db/generated/
git commit -m "feat: manual callback endpoint + auto_callback PATCH support"
```

---

## Task 10: Document the API surface

**Files:**
- Modify: `backend/docs/API.md`

- [ ] **Step 1: Document the new task_card fields**

In `backend/docs/API.md`, find the `TaskCard` schema section. Add:

```markdown
- `kind` (string): `"main"` (the project's auto-created manager card holding Jeff) or `"normal"`. Each project has exactly one `main` card, created automatically with the project.
- `manager_agent_id` (string|null): on a `main` card, the built-in Jeff agent that coordinates cross-card callbacks; null on normal cards.
- `auto_callback` (bool): when true, this card's run completions auto-post a cross-card callback to the project's main card.
```

- [ ] **Step 2: Document the PATCH field + callback endpoint + event**

Add to the `PATCH /tasks/{task_id}` section: `auto_callback` (bool, optional) toggles auto-callback.

Add a new endpoint entry:

```markdown
### POST /api/v1/tasks/{task_id}/callback

Manually fire a cross-card callback: posts a `role='system'` `BRAINROT_CALLBACK`
message into the project's main card summarizing this card's latest terminal run
(status + the agent's last message + deep link), waking Jeff to aggregate.
Returns `204`. `400` if the card has no completed run.
```

Add to the WS events section:

```markdown
- `task.callback` (scope `task`, id = main card id): payload `{ child_card_id, run_id, status }`. Fired when a sub-card callback lands on a project's main card.
```

- [ ] **Step 3: Commit**

```bash
cd backend && git add docs/API.md
git commit -m "docs: document cross-card callback fields, endpoint, and event"
```

---

## Task 11: Bootstrap Vitest in frontend2

**Files:**
- Create: `frontend2/vitest.config.ts`
- Create: `frontend2/vitest.setup.ts`
- Modify: `frontend2/package.json` (add `test` script + devDeps if missing)

frontend2 has no test suite. Copy the proven setup from `frontend/` (which uses Vitest + Testing Library). Verify `frontend/vitest.config.ts` first and mirror its essentials (jsdom env, path alias `@`, setup file).

- [ ] **Step 1: Inspect the frontend/ vitest config to mirror it**

Read `frontend/vitest.config.ts` and `frontend/package.json` test deps. Note the exact `@`-alias and jsdom env config.

- [ ] **Step 2: Write the vitest config**

Create `frontend2/vitest.config.ts` (mirror frontend/'s, pointing at frontend2 paths):

```ts
import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import path from "node:path";

export default defineConfig({
  plugins: [react()],
  test: {
    environment: "jsdom",
    globals: true,
    setupFiles: ["./vitest.setup.ts"],
  },
  resolve: {
    alias: { "@": path.resolve(__dirname, ".") },
  },
});
```

- [ ] **Step 3: Write the setup file**

Create `frontend2/vitest.setup.ts`:

```ts
import "@testing-library/jest-dom/vitest";
```

- [ ] **Step 4: Add devDeps + test script**

Ensure `frontend2/package.json` has (match versions to `frontend/`'s lockfile): `vitest`, `@vitejs/plugin-react`, `@testing-library/react`, `@testing-library/jest-dom`, `jsdom`. Add scripts:

```json
"test": "vitest run",
"test:watch": "vitest"
```

Run: `cd frontend2 && pnpm install`
Expected: deps installed.

- [ ] **Step 5: Smoke test**

Create a throwaway `frontend2/lib/smoke.test.ts`:

```ts
import { describe, it, expect } from "vitest";
describe("smoke", () => { it("runs", () => { expect(1 + 1).toBe(2); }); });
```

Run: `cd frontend2 && pnpm test`
Expected: 1 passing test. Then delete the smoke file: `rm frontend2/lib/smoke.test.ts`.

- [ ] **Step 6: Commit**

```bash
cd frontend2 && git add vitest.config.ts vitest.setup.ts package.json pnpm-lock.yaml
git commit -m "chore: bootstrap vitest test suite in frontend2"
```

---

## Task 12: Frontend2 types + callback mutation

**Files:**
- Modify: `frontend2/lib/api/types.ts` (extend `TaskCard` + `PatchTaskInput`)
- Modify: `frontend2/lib/api/tasks.ts` (add `callback` fn)
- Create: `frontend2/hooks/useTaskCallback.ts`
- Test: `frontend2/lib/api/tasks.test.ts` (new)

- [ ] **Step 1: Extend the types**

In `frontend2/lib/api/types.ts`, extend `TaskCard` (currently lines 33-48) — add inside the interface:

```ts
  kind?: "main" | "normal";
  manager_agent_id?: string | null;
  auto_callback?: boolean;
```

Extend `PatchTaskInput` (lines 282-286):

```ts
export interface PatchTaskInput {
  status?: TaskStatus;
  title?: string;
  summary?: string;
  auto_callback?: boolean;
}
```

- [ ] **Step 2: Add the callback API fn**

In `frontend2/lib/api/tasks.ts`, add to the `tasksApi` object:

```ts
  callback: (taskId: string) =>
    apiFetch<void>(`/api/v1/tasks/${taskId}/callback`, { method: "POST" }),
```

- [ ] **Step 3: Write the failing test**

Create `frontend2/lib/api/tasks.test.ts`:

```ts
import { describe, it, expect, vi, beforeEach } from "vitest";
import { tasksApi } from "./tasks";

describe("tasksApi.callback", () => {
  beforeEach(() => {
    vi.restoreAllMocks();
  });
  it("POSTs to the callback endpoint", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(null, { status: 204 }),
    );
    vi.stubGlobal("fetch", fetchMock);
    await tasksApi.callback("task-123");
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining("/api/v1/tasks/task-123/callback"),
      expect.objectContaining({ method: "POST" }),
    );
  });
});
```

- [ ] **Step 4: Run it**

Run: `cd frontend2 && pnpm vitest run lib/api/tasks.test.ts`
Expected: PASS (callback fn calls fetch with POST). If `apiFetch` prefixes a base URL, `stringContaining` still matches.

- [ ] **Step 5: Add the mutation hook**

Create `frontend2/hooks/useTaskCallback.ts` (mirror `useCancelRun.ts`):

```ts
"use client";
import { useMutation } from "@tanstack/react-query";
import { tasksApi } from "@/lib/api/tasks";

export function useTaskCallback(taskId: string) {
  return useMutation({
    mutationFn: () => tasksApi.callback(taskId),
  });
}
```

- [ ] **Step 6: Typecheck**

Run: `cd frontend2 && pnpm typecheck`
Expected: clean (the real gate per CLAUDE.md; ESLint is broken at config layer, skip it).

- [ ] **Step 7: Commit**

```bash
cd frontend2 && git add lib/api/types.ts lib/api/tasks.ts hooks/useTaskCallback.ts lib/api/tasks.test.ts
git commit -m "feat: frontend2 task callback type + mutation hook"
```

---

## Task 13: Stash terminal run outcome per task (store + WS)

**Files:**
- Modify: `frontend2/lib/store/chat-ui.ts` (add `latestRunOutcome` to `TaskUIState` + setter)
- Modify: `frontend2/lib/ws/handlers.ts` (`onRunCompleted` writes it)
- Test: `frontend2/lib/store/chat-ui.test.ts` (new)

The banner must render for failed/canceled runs, which produce no `result` message. So drive it from `run.completed` (which fires for all three terminal states) stashed in the per-task store.

- [ ] **Step 1: Add field + setter to the store**

In `frontend2/lib/store/chat-ui.ts`, add to `TaskUIState` (after `traceAgentId`):

```ts
  latestRunOutcome: {
    runId: string;
    status: "done" | "failed" | "canceled";
    completedAt: string;
  } | null;
```

In the store's `ChatUIStore` interface add:

```ts
  setRunOutcome: (
    taskId: string,
    outcome: { runId: string; status: "done" | "failed" | "canceled"; completedAt: string },
  ) => void;
```

Find `ensureTask` / the default `TaskUIState` literal and add `latestRunOutcome: null` to the defaults. Implement the setter (mirror `setScrollAnchor`):

```ts
  setRunOutcome: (taskId, outcome) =>
    set((state) => {
      const byTask = ensureTask(state.byTask, taskId);
      return {
        byTask: { ...byTask, [taskId]: { ...byTask[taskId]!, latestRunOutcome: outcome } },
      };
    }),
```

- [ ] **Step 2: Write the failing store test**

Create `frontend2/lib/store/chat-ui.test.ts`:

```ts
import { describe, it, expect, beforeEach } from "vitest";
import { useChatUIStore } from "./chat-ui";

beforeEach(() => {
  useChatUIStore.setState({ byTask: {} });
});

describe("ChatUIStore.setRunOutcome", () => {
  it("stashes the latest terminal run outcome per task", () => {
    useChatUIStore.getState().setRunOutcome("t1", {
      runId: "run1",
      status: "failed",
      completedAt: "2026-05-31T10:00:00Z",
    });
    const o = useChatUIStore.getState().byTask["t1"]!.latestRunOutcome;
    expect(o?.status).toBe("failed");
    expect(o?.runId).toBe("run1");
  });

  it("defaults to null on a fresh task", () => {
    useChatUIStore.getState().setScrollAnchor("t9", "manual");
    expect(useChatUIStore.getState().byTask["t9"]!.latestRunOutcome).toBeNull();
  });
});
```

- [ ] **Step 3: Run it**

Run: `cd frontend2 && pnpm vitest run lib/store/chat-ui.test.ts`
Expected: PASS.

- [ ] **Step 4: Write outcome from the WS handler**

In `frontend2/lib/ws/handlers.ts`, `onRunCompleted` (lines 206-218) currently only invalidates caches and has no store access. Import the store and write the outcome. Add at top of the file:

```ts
import { useChatUIStore } from "@/lib/store/chat-ui";
```

Inside `onRunCompleted`, after the existing invalidations, add:

```ts
  useChatUIStore.getState().setRunOutcome(taskId, {
    runId: ev.payload.run_id,
    status: ev.payload.status,
    completedAt: new Date().toISOString(),
  });
```

- [ ] **Step 5: Typecheck**

Run: `cd frontend2 && pnpm typecheck`
Expected: clean.

- [ ] **Step 6: Commit**

```bash
cd frontend2 && git add lib/store/chat-ui.ts lib/ws/handlers.ts lib/store/chat-ui.test.ts
git commit -m "feat: stash terminal run outcome per task for callback banner"
```

---

## Task 14: CallbackBanner component + mount + DESIGN.md

**Files:**
- Create: `frontend2/components/chat/CallbackBanner.tsx`
- Modify: `frontend2/components/chat/MessageList.tsx` (mount the banner once, below the stream)
- Modify: `frontend2/DESIGN.md`
- Test: `frontend2/components/chat/CallbackBanner.test.tsx` (new)

The banner renders from the per-task `latestRunOutcome` (set in Task 13), not from a `result` message — so it appears for done/failed/canceled. It shows two actions: "继续在这张卡干" (dismiss) and "满意了，回调 Jeff" (fire callback). It only renders the callback button on a `kind!=='main'` card (don't offer Jeff-callback on the main card). Use the dark `Button` atom.

- [ ] **Step 1: Write the failing component test**

Create `frontend2/components/chat/CallbackBanner.test.tsx`:

```tsx
import { describe, it, expect, beforeEach, vi } from "vitest";
import { render, screen, fireEvent } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { CallbackBanner } from "./CallbackBanner";
import { useChatUIStore } from "@/lib/store/chat-ui";

function wrap(ui: React.ReactNode) {
  const qc = new QueryClient();
  return render(<QueryClientProvider client={qc}>{ui}</QueryClientProvider>);
}

beforeEach(() => {
  useChatUIStore.setState({ byTask: {} });
  vi.restoreAllMocks();
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(null, { status: 204 })));
});

describe("CallbackBanner", () => {
  it("renders nothing when no terminal run outcome", () => {
    const { container } = wrap(<CallbackBanner taskId="t1" kind="normal" />);
    expect(container.firstChild).toBeNull();
  });

  it("shows two buttons after a run completes on a normal card", () => {
    useChatUIStore.getState().setRunOutcome("t1", {
      runId: "r1", status: "done", completedAt: "2026-05-31T10:00:00Z",
    });
    wrap(<CallbackBanner taskId="t1" kind="normal" />);
    expect(screen.getByText("继续在这张卡干")).toBeInTheDocument();
    expect(screen.getByText("满意了，回调 Jeff")).toBeInTheDocument();
  });

  it("dismiss hides the banner", () => {
    useChatUIStore.getState().setRunOutcome("t1", {
      runId: "r1", status: "done", completedAt: "2026-05-31T10:00:00Z",
    });
    wrap(<CallbackBanner taskId="t1" kind="normal" />);
    fireEvent.click(screen.getByText("继续在这张卡干"));
    expect(screen.queryByText("满意了，回调 Jeff")).toBeNull();
  });

  it("does not offer callback on a main card", () => {
    useChatUIStore.getState().setRunOutcome("m1", {
      runId: "r1", status: "done", completedAt: "2026-05-31T10:00:00Z",
    });
    wrap(<CallbackBanner taskId="m1" kind="main" />);
    expect(screen.queryByText("满意了，回调 Jeff")).toBeNull();
  });
});
```

- [ ] **Step 2: Run it to verify it fails**

Run: `cd frontend2 && pnpm vitest run components/chat/CallbackBanner.test.tsx`
Expected: FAIL (component doesn't exist).

- [ ] **Step 3: Implement the component**

Create `frontend2/components/chat/CallbackBanner.tsx`:

```tsx
"use client";
import { useState } from "react";
import { Button } from "@/components/ui/Button";
import { useChatUIStore } from "@/lib/store/chat-ui";
import { useTaskCallback } from "@/hooks/useTaskCallback";

interface CallbackBannerProps {
  taskId: string;
  kind?: "main" | "normal";
}

const STATUS_LABEL: Record<string, string> = {
  done: "已完成",
  failed: "失败",
  canceled: "已中断",
};

export function CallbackBanner({ taskId, kind = "normal" }: CallbackBannerProps) {
  const outcome = useChatUIStore((s) => s.byTask[taskId]?.latestRunOutcome ?? null);
  const [dismissed, setDismissed] = useState<string | null>(null);
  const callback = useTaskCallback(taskId);

  if (!outcome) return null;
  if (dismissed === outcome.runId) return null;

  const isMain = kind === "main";

  return (
    <div className="px-1 py-2">
      <div className="flex items-center gap-3 rounded-md border border-line-soft bg-[#161616] px-3 py-2 text-[13px] text-t-2">
        <span className="flex-1">
          本卡 run {STATUS_LABEL[outcome.status] ?? outcome.status}。
          {isMain ? "" : "要继续在这张卡推进，还是把结果回调给 Jeff？"}
        </span>
        <Button
          variant="ghost"
          size="sm"
          onClick={() => setDismissed(outcome.runId)}
        >
          继续在这张卡干
        </Button>
        {!isMain && (
          <Button
            variant="primary"
            size="sm"
            disabled={callback.isPending}
            onClick={() =>
              callback.mutate(undefined, {
                onSuccess: () => setDismissed(outcome.runId),
              })
            }
          >
            满意了，回调 Jeff
          </Button>
        )}
      </div>
    </div>
  );
}
```

Confirm the dark token class names (`border-line-soft`, `bg-[#161616]`, `text-t-2`) against `frontend2/DESIGN.md` Tokens section + how `SystemParts.tsx` ResultBanner styles itself — reuse the exact tokens it uses.

- [ ] **Step 4: Run the test to verify it passes**

Run: `cd frontend2 && pnpm vitest run components/chat/CallbackBanner.test.tsx`
Expected: PASS (all 4 cases).

- [ ] **Step 5: Mount the banner in the stream container**

In `frontend2/components/chat/MessageList.tsx`, the container renders the visible message list. Mount `<CallbackBanner>` once after the list (it needs `taskId` — already a prop — and the card `kind`). Import it and the task:

```tsx
import { CallbackBanner } from "./CallbackBanner";
```

The card kind: `MessageList` has `taskId`; read the task from the tasks cache via the existing task hook used in the page (e.g. `useTask` / from `useTaskMessages` neighbors). If the kind isn't readily available in `MessageList`, pass it down from `ChatPane` (which already receives `task` as a prop per the page: `<ChatPane ... task={task ?? found} />`). Preferred: add a `kind` prop to `MessageList` threaded from `ChatPane`'s `task.kind`, then:

```tsx
  // after the mapped message list, before the closing container tag:
  <CallbackBanner taskId={taskId} kind={kind} />
```

If threading a prop is heavy, mount `<CallbackBanner taskId={taskId} kind={task?.kind} />` directly in `ChatPane.tsx` below `<MessageList/>` instead — either placement is fine; pick the one that already has `task.kind` in scope.

- [ ] **Step 6: Typecheck + run frontend2 tests**

Run: `cd frontend2 && pnpm typecheck && pnpm vitest run`
Expected: typecheck clean; all tests pass.

- [ ] **Step 7: Update DESIGN.md**

In `frontend2/DESIGN.md`, under the "Component atoms" or "View rules" section, add an entry describing the CallbackBanner: a quiet bordered strip that appears below the chat stream when a run reaches a terminal state, offering "继续在这张卡干" (ghost) and "满意了，回调 Jeff" (primary, hidden on main cards). Note it uses the same surface tokens as ResultBanner (`bg-[#161616]`, `border-line-soft`).

- [ ] **Step 8: Commit**

```bash
cd frontend2 && git add components/chat/CallbackBanner.tsx components/chat/CallbackBanner.test.tsx components/chat/MessageList.tsx components/task-detail/ChatPane.tsx DESIGN.md
git commit -m "feat: cross-card callback banner with continue/callback actions"
```

---

## Task 15: Full-stack verification + final review

**Files:** none (verification only)

- [ ] **Step 1: Backend full suite**

Run: `cd backend && go build ./... && go test -short ./... && go test -tags=integration ./...`
Expected: all PASS. (Integration needs the Docker DB on 5433 — `./scripts/db-up.sh` first.)

- [ ] **Step 2: Frontend2 gates**

Run: `cd frontend2 && pnpm typecheck && pnpm vitest run`
Expected: typecheck clean; all tests pass. (Skip `pnpm lint` — ESLint config is broken per memory; tsc is the gate.)

- [ ] **Step 3: Code review the full diff**

Per backend/CLAUDE.md mandate, run the **code-reviewer** agent over the entire branch diff (backend + frontend2 + examples). Address CRITICAL and HIGH findings; fix MEDIUM where reasonable. Re-run the relevant test suite after any fix.

- [ ] **Step 4: Manual smoke (optional but recommended)**

Bring up the stack (per workspace CLAUDE.md: build daemon, start server, frontend2 dev, proxy, electron) and verify: creating a new project shows a "· 总管" main card; a sub-card run completing surfaces the callback banner; clicking "回调 Jeff" posts a `BRAINROT_CALLBACK` system message into the main card.

- [ ] **Step 5: Final commit (if any review fixes)**

```bash
git add -A && git commit -m "fix: address code-review findings on cross-card callback"
```

---

## Self-Review notes (for the implementer)

- **Spec coverage:** §7.1 (schema) → Tasks 1-2; §7.1.1 (auto-create main+Jeff) → Tasks 3-5; §7.2 (server callback, not @; main-card skip) → Tasks 6-8; §7.3 (structured payload) → Task 6; §7.4 (manual+auto, depth ceiling, exactly-once) → Tasks 8-9; §7.5 (Jeff prompt) → Task 5; §7.6 (frontend) → Tasks 12-14. The "wake Jeff by enqueue" sub-decision (§7.2) **shipped in this milestone** (not deferred): `wakeManagerAgent` (callback.go) enqueues a run on the main card's manager agent, and `Project.Create` binds Jeff to the creator's active runtime so the wake has a runtime to target. When Jeff is unbound the path degrades to message-only.
- **WIP model-pin (shipped, integration-asserted):** `Project.Create` pins the auto-provisioned per-project Jeff agent's `Model` to the full CLI id `claude-opus-4-7` (project.go), asserted by `project_callback_test.go` (`//go:build integration`). This is exercised by `go test -tags=integration` only — `go test -short ./...` does not cover it (see the WIP-1 verification note).
- **Known follow-ups not in this milestone:** `frontend2` per-card auto_callback toggle UI (the switch) — the field + PATCH ship here, the toggle control is a small follow-up once a settings surface exists; re-waking Jeff when a concurrent callback was deduped (ON CONFLICT) while Jeff was mid-run is a deferred liveness follow-up (must not teach `promoteQueued` about system messages, per spec §10.2). The independent `author_id` CLI bug (BACKEND_GAPS #37) is out of scope.
- **Type consistency:** sqlc-generated names (`CreateMainCardParams`, `SetMainCardManagerParams`, `SetTaskAutoCallbackParams`, `GetLatestTerminalRunForCard`) must be confirmed against generated output after each `sqlc generate` — adjust call sites if sqlc pluralizes/cases differently. `latestRunOutcome` shape is identical in store (Task 13) and component (Task 14).

---

## WIP-1 verification record (model-pin)

> Resolves the forward reference above ("see the WIP-1 verification note"). Per code-review spec `WIP-1`, the model-pin's only assertion (`project_callback_test.go:41-43`) is `//go:build integration`, so `go test -short ./...` — the green bar the WIP shipped under — proves nothing about it. The pin must be verified under the integration tag against the Docker DB before committing.

- **What is pinned:** `Project.Create` sets the auto-provisioned per-project Jeff agent's `Model` to the full CLI id `claude-opus-4-7` (`internal/service/project.go:63-66`), matching the convention in `docs/API.md` and `seed_qa.sql`. The daemon passes it verbatim as `claude --model claude-opus-4-7`.
- **Verification command:** `go test -tags=integration -run TestProjectCreate_ProvisionsMainCardAndJeff ./internal/service/` (Docker Postgres on `:5433`; testcontainers spins its own ephemeral DB).
- **Result (2026-06-03):** `--- PASS: TestProjectCreate_ProvisionsMainCardAndJeff (6.11s)` — the test reads back the provisioned Jeff agent and asserts `jeff.Model.Valid && jeff.Model.String == "claude-opus-4-7"`. Full gate (`go vet ./...`, `go build ./...`, `go test -short ./...`) also green.
- **Standing note:** any future change to the pinned model or to Jeff provisioning must be re-verified under `-tags=integration`; `-short` does not exercise the assertion.
