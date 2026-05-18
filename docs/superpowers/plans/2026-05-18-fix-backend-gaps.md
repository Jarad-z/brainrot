# Backend Gaps Cleanup Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close the nine open items in `D:\brainrot_frontend\docs\BACKEND_GAPS.md` (#19, #20, #21, #22, #23, #24, #25, #26, #27) by adding missing routes/handlers, decoding `jsonb` columns before serializing, flipping `runtime.online` on WS connect/disconnect, and unwrapping `/me/pending-approvals` to a bare array.

**Architecture:**
- Route additions live in `cmd/server/router.go` and call into existing services or two new handlers (`MemberHandler`, `AgentDetailHandler` extension).
- jsonb decoding is centralized in a single helper (`internal/handler/jsonb.go`) used by agent + message handlers so the wire JSON contains real objects, not base64.
- Daemon WS connect/disconnect now toggles `agent_runtime.online` directly (new sqlc query `SetRuntimeOnline`).
- `/me/pending-approvals` is changed from `{count, items}` to a bare `PendingItem[]` (count is `len(items)` on the client). The `count_only=1` branch is preserved as `{count}` because it's a different shape on purpose.

**Tech Stack:** Go 1.22, chi router, pgx/v5, sqlc, golang-migrate, gorilla/websocket, testify, testcontainers-go (Postgres 17). Tests use `//go:build integration` for service-level and `//go:build e2e` for end-to-end.

---

## File Structure

**New files:**
- `internal/handler/jsonb.go` — shared `decodeJSON([]byte) any` + `decodeAgent` / `decodeMessage` view-model converters.
- `internal/handler/member.go` — `MemberHandler` (List, UpdateRole, Remove).
- `internal/handler/invitation.go` — `InvitationHandler.Invite` (POST by email).
- `internal/handler/runs.go` — `GapHandler.ListTaskRuns` (or new `RunsHandler`).
- `pkg/db/queries/invitations.sql` (none for v1 — see Task 1 decision: we do direct add-by-email, no separate invitation table).
- Tests next to each new handler/service.

**Modified files:**
- `internal/handler/agent.go` — add `Get` + `Patch`; switch list/create/get/update to decoded view model.
- `internal/handler/frontend_gaps.go` — `MyPendingApprovals` returns bare array; `ListTaskMessagesPaged` & legacy list use decoded message view model.
- `internal/handler/message.go` — `List` + `Append` return decoded view model.
- `internal/handler/daemon_ws.go` — flip `online=true` on WS connect; `online=false` on disconnect.
- `internal/service/agent.go` — add `Update(ctx, caller, id, in)`.
- `internal/service/workspace.go` — add `ListMembers`, `InviteByEmail`.
- `internal/service/runtime.go` — add `SetOnline(ctx, id, online)`.
- `pkg/db/queries/workspaces.sql` — add `ArchiveWorkspace` (optional; skipped — see decision in Task 11).
- `pkg/db/queries/runtimes.sql` — add `SetRuntimeOnline`.
- `cmd/server/router.go` — wire new routes.
- `test/e2e/harness_test.go` — wire new routes for e2e coverage.
- `internal/handler/handler_test_helpers_test.go` — same for integration tests.

---

## Conventions

- **TDD:** write failing test → confirm fail → minimal impl → confirm pass → commit. Each task is one commit unless explicitly batched.
- **Test build tags:** `//go:build integration` for service + handler tests that spin up a Postgres container via `testdb.Start(t)`. `//go:build e2e` for harness-based tests.
- **Run integration tests with:** `go test -tags=integration ./internal/service/... ./internal/handler/...`
- **Run e2e tests with:** `go test -tags=e2e ./test/e2e/...`
- **Run everything with:** `go test -tags='integration e2e' ./...`
- **Windows note (per memory):** no `-race` locally (no gcc). Migrations use opaque file URL (`file:D:/...`) — already handled by `testdb`.
- **Commit format:** `type: short description` (e.g. `feat: expose GET/PATCH /agents/{id}`).

---

## Task 1: Add `SetRuntimeOnline` query and service method (#25 part 1)

**Files:**
- Modify: `pkg/db/queries/runtimes.sql`
- Modify: `internal/service/runtime.go`
- Test: `internal/service/runtime_test.go` (file exists)

`SetRuntimeOnline` flips `online` directly without touching `last_heartbeat` (heartbeat still owns that column). This is what daemon WS connect/disconnect calls into.

- [ ] **Step 1: Add the SQL query**

Append to `pkg/db/queries/runtimes.sql`:

```sql
-- name: SetRuntimeOnline :exec
UPDATE agent_runtime SET online = $2 WHERE id = $1 AND revoked = false;
```

- [ ] **Step 2: Regenerate sqlc**

Run: `sqlc generate` (executed from repo root; config is `sqlc.yaml`).

Expected: `pkg/db/generated/runtimes.sql.go` gains a `SetRuntimeOnline(ctx, SetRuntimeOnlineParams{ID, Online})` method.

- [ ] **Step 3: Write the failing test**

Append to `internal/service/runtime_test.go`:

```go
func TestRuntime_SetOnline_FlipsImmediately(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@rt", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "rt-online")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")

	// Fresh runtime starts offline (no heartbeat yet).
	got, err := rtSvc.Get(ctx, r.ID)
	require.NoError(t, err)
	require.False(t, got.Online)

	// Flip online (simulating WS connect).
	require.NoError(t, rtSvc.SetOnline(ctx, r.ID, true))
	got, _ = rtSvc.Get(ctx, r.ID)
	require.True(t, got.Online)

	// Flip back (simulating WS disconnect).
	require.NoError(t, rtSvc.SetOnline(ctx, r.ID, false))
	got, _ = rtSvc.Get(ctx, r.ID)
	require.False(t, got.Online)
}
```

- [ ] **Step 4: Run test, confirm fail**

Run: `go test -tags=integration -run TestRuntime_SetOnline_FlipsImmediately ./internal/service/`
Expected: FAIL with `rtSvc.SetOnline undefined`.

- [ ] **Step 5: Add the service method**

Append to `internal/service/runtime.go`:

```go
// SetOnline flips agent_runtime.online for the runtime. Called by the daemon
// WS handler on connect (true) and disconnect (false) so list endpoints
// reflect immediate liveness instead of waiting for the next heartbeat.
func (s *Runtime) SetOnline(ctx context.Context, runtimeID uuid.UUID, online bool) error {
	return s.q.SetRuntimeOnline(ctx, dbgen.SetRuntimeOnlineParams{
		ID:     runtimeID,
		Online: online,
	})
}
```

- [ ] **Step 6: Run test, confirm pass**

Run: `go test -tags=integration -run TestRuntime_SetOnline_FlipsImmediately ./internal/service/`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add pkg/db/queries/runtimes.sql pkg/db/generated/runtimes.sql.go internal/service/runtime.go internal/service/runtime_test.go
git commit -m "feat(runtime): add SetOnline for WS-driven online flip (#25)"
```

---

## Task 2: Flip `online` on daemon WS connect / disconnect (#25 part 2)

**Files:**
- Modify: `internal/handler/daemon_ws.go`
- Test: `test/e2e/daemon_lifecycle_test.go` (file exists — extend it)

- [ ] **Step 1: Write the failing test**

Append to `test/e2e/daemon_lifecycle_test.go`:

```go
func TestDaemon_WSConnect_FlipsOnlineImmediately(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	owner, _ := h.Auth.Register(ctx, "ws-online@x", "O", "pwpw1234")
	w, _ := h.Workspace.Create(ctx, owner.ID, "W", "ws-online")
	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)

	h.StartDaemon(ctx, "d1", nil, tok)

	// Wait up to 2s for online=true. With the fix, this should land in <300ms
	// (WS dial); without it, daemon would need to send a heartbeat (500ms test interval).
	require.Eventually(t, func() bool {
		rows, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rows) == 1 && rows[0].Online
	}, 2*time.Second, 30*time.Millisecond, "runtime did not flip online via WS connect")
}
```

Note: this test passes today only because heartbeat is set to 500ms. The point of the fix is correctness: connect must flip it, independent of heartbeat cadence. To make the test prove the fix, also add this **disconnect** assertion (which the current code CANNOT pass because online is only flipped by heartbeat → stale daemon stays online until sweeper):

```go
func TestDaemon_WSDisconnect_FlipsOfflineImmediately(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	owner, _ := h.Auth.Register(ctx, "ws-off@x", "O", "pwpw1234")
	w, _ := h.Workspace.Create(ctx, owner.ID, "W", "ws-off")
	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	d := h.StartDaemon(ctx, "d1", nil, tok)

	require.Eventually(t, func() bool {
		rows, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rows) == 1 && rows[0].Online
	}, 2*time.Second, 30*time.Millisecond)

	d.Stop()

	require.Eventually(t, func() bool {
		rows, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rows) == 1 && !rows[0].Online
	}, 2*time.Second, 30*time.Millisecond, "runtime did not flip offline on WS disconnect")
}
```

- [ ] **Step 2: Run test, confirm fail**

Run: `go test -tags=e2e -run TestDaemon_WSDisconnect_FlipsOfflineImmediately ./test/e2e/`
Expected: FAIL — the runtime stays `online=true` after Stop until the 60s sweeper runs.

- [ ] **Step 3: Wire SetOnline into the WS handler**

Replace `Serve` in `internal/handler/daemon_ws.go` (lines 18-42):

```go
func (h *DaemonWSHandler) Serve(w http.ResponseWriter, r *http.Request) {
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
		log.Printf("daemon ws: upgrade error runtime=%s: %v", id, err)
		return
	}
	log.Printf("daemon ws: connected runtime=%s", id)

	// Background ctx — r.Context is canceled when this handler returns, but
	// the WS client runs past handler return. See [[ws-handler-context]].
	bgctx := context.Background()
	if err := h.Svc.SetOnline(bgctx, id, true); err != nil {
		log.Printf("daemon ws: SetOnline(true) runtime=%s: %v", id, err)
	}
	defer func() {
		if err := h.Svc.SetOnline(bgctx, id, false); err != nil {
			log.Printf("daemon ws: SetOnline(false) runtime=%s: %v", id, err)
		}
	}()

	c := daemonws.NewClient(id, conn, h.Hub)
	c.Run(bgctx)
}
```

- [ ] **Step 4: Run tests, confirm pass**

Run: `go test -tags=e2e -run TestDaemon_WS ./test/e2e/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/daemon_ws.go test/e2e/daemon_lifecycle_test.go
git commit -m "fix(daemon): flip runtime.online on WS connect/disconnect (#25)"
```

---

## Task 3: Decode `jsonb` columns in agent responses (#21)

**Files:**
- Create: `internal/handler/jsonb.go`
- Modify: `internal/handler/agent.go`
- Test: `internal/handler/agent_jsonb_test.go` (new)
- Modify: `internal/handler/handler_test_helpers_test.go` (wire `Get` + `Patch` once Task 4 lands; for now only the existing routes are needed)

**Why a wrapper:** the sqlc-generated `dbgen.Agent` struct has `CustomEnv []byte`. We can't change that (sqlc owns it). Instead, when serializing for HTTP, we project to an `AgentView` struct where those three fields are typed JSON objects.

- [ ] **Step 1: Create the decoder helper**

Create `internal/handler/jsonb.go`:

```go
package handler

import (
	"encoding/json"

	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// AgentView is the wire representation of an agent — same fields as dbgen.Agent,
// but custom_env / custom_args / mcp_config are decoded so they appear in JSON
// as real objects/arrays instead of base64 strings.
type AgentView struct {
	dbgen.Agent
	CustomEnv  map[string]string `json:"custom_env"`
	CustomArgs []string          `json:"custom_args"`
	McpConfig  map[string]any    `json:"mcp_config"`
}

// MarshalJSON shadows the embedded struct's base64 fields by emitting a
// flattened object with decoded values. We can't rely on Go's default
// embedding because both the outer and embedded structs have json:"custom_env"
// and the outer wins only via explicit marshaling.
func (a AgentView) MarshalJSON() ([]byte, error) {
	type alias struct {
		dbgen.Agent
		CustomEnv  map[string]string `json:"custom_env"`
		CustomArgs []string          `json:"custom_args"`
		McpConfig  map[string]any    `json:"mcp_config"`
	}
	// Zero out the []byte fields on the embedded copy so they don't double-emit.
	emb := a.Agent
	emb.CustomEnv = nil
	emb.CustomArgs = nil
	emb.McpConfig = nil
	return json.Marshal(alias{Agent: emb, CustomEnv: a.CustomEnv, CustomArgs: a.CustomArgs, McpConfig: a.McpConfig})
}

func toAgentView(a dbgen.Agent) AgentView {
	v := AgentView{Agent: a}
	if len(a.CustomEnv) > 0 {
		_ = json.Unmarshal(a.CustomEnv, &v.CustomEnv)
	}
	if v.CustomEnv == nil {
		v.CustomEnv = map[string]string{}
	}
	if len(a.CustomArgs) > 0 {
		_ = json.Unmarshal(a.CustomArgs, &v.CustomArgs)
	}
	if v.CustomArgs == nil {
		v.CustomArgs = []string{}
	}
	if len(a.McpConfig) > 0 {
		_ = json.Unmarshal(a.McpConfig, &v.McpConfig)
	}
	if v.McpConfig == nil {
		v.McpConfig = map[string]any{}
	}
	return v
}

func toAgentViews(agents []dbgen.Agent) []AgentView {
	out := make([]AgentView, 0, len(agents))
	for _, a := range agents {
		out = append(out, toAgentView(a))
	}
	return out
}
```

**Self-check on the MarshalJSON dodge:** the embedded `dbgen.Agent` already has `CustomEnv []byte` with the same json tag, which would collide. The `alias` type with a zero-byte embedded struct shadows it. Simpler alternative if this doesn't work in practice: drop the embedding and define a flat `AgentView` struct copying every field by hand. Try the embedding first; fall back to the flat layout if `go vet` or marshaling complains about duplicate tags.

- [ ] **Step 2: Write the failing handler test**

Create `internal/handler/agent_jsonb_test.go`:

```go
//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestAgent_ListReturnsDecodedJSONB(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "j@b64", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "b64")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	_, err := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w1", Name: "W",
		CustomEnv:  map[string]string{"ANTHROPIC_API_KEY": "sk-x"},
		CustomArgs: []string{"--verbose"},
		MCPConfig:  map[string]any{"servers": []any{"foo"}},
	})
	require.NoError(t, err)

	// Wire a router that does auth via header session and list agents.
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	agh := &handler.AgentHandler{Svc: agSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/workspaces/{ws_id}/agents", agh.List)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)

	loginReq, _ := http.NewRequest("POST", srv.URL+"/api/v1/auth/login",
		strings.NewReader(`{"email":"j@b64","password":"pwpw1234"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginResp, err := http.DefaultClient.Do(loginReq)
	require.NoError(t, err)
	defer loginResp.Body.Close()
	require.Equal(t, http.StatusNoContent, loginResp.StatusCode)
	cookies := loginResp.Cookies()

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/agents", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	// Decode the wire bytes as a permissive shape and assert custom_env is an
	// object (not a base64 string).
	var body []map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Len(t, body, 1)
	env, ok := body[0]["custom_env"].(map[string]any)
	require.True(t, ok, "custom_env should be an object, got %T (%v)", body[0]["custom_env"], body[0]["custom_env"])
	require.Equal(t, "sk-x", env["ANTHROPIC_API_KEY"])
	args, ok := body[0]["custom_args"].([]any)
	require.True(t, ok, "custom_args should be an array, got %T", body[0]["custom_args"])
	require.Equal(t, "--verbose", args[0])
}
```

- [ ] **Step 3: Run test, confirm fail**

Run: `go test -tags=integration -run TestAgent_ListReturnsDecodedJSONB ./internal/handler/`
Expected: FAIL — `custom_env` arrives as a base64 string, type assertion to `map[string]any` fails.

- [ ] **Step 4: Switch agent handler to view model**

Edit `internal/handler/agent.go`:

In `List` (line 45), replace `writeJSON(w, http.StatusOK, agents)` with:

```go
writeJSON(w, http.StatusOK, toAgentViews(agents))
```

In `Create` (line 104), replace `writeJSON(w, http.StatusCreated, ag)` with:

```go
writeJSON(w, http.StatusCreated, toAgentView(ag))
```

- [ ] **Step 5: Run test, confirm pass**

Run: `go test -tags=integration -run TestAgent_ListReturnsDecodedJSONB ./internal/handler/`
Expected: PASS.

If MarshalJSON produces duplicate keys (go vet warning or runtime collision), fall back to a flat struct: copy every dbgen.Agent field explicitly into AgentView without embedding.

- [ ] **Step 6: Commit**

```bash
git add internal/handler/jsonb.go internal/handler/agent.go internal/handler/agent_jsonb_test.go
git commit -m "feat(agent): decode jsonb columns before JSON response (#21)"
```

---

## Task 4: Add `GET /agents/{id}` and `PATCH /agents/{id}` (#22)

**Files:**
- Modify: `internal/service/agent.go` (add `Update`)
- Modify: `internal/handler/agent.go` (add `Get`, `Patch`)
- Modify: `cmd/server/router.go` (wire routes)
- Modify: `test/e2e/harness_test.go` (wire routes for e2e)
- Modify: `internal/handler/handler_test_helpers_test.go` (wire routes for integration handler tests)
- Test: extend `internal/service/agent_test.go` and add `internal/handler/agent_crud_test.go`

- [ ] **Step 1: Write the failing service test**

Append to `internal/service/agent_test.go`:

```go
func TestAgent_Update_RoundtripsJSONB(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@upd", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "upd")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w1", Name: "Writer",
	})

	updated, err := agSvc.Update(ctx, owner.ID, ag.ID, service.AgentInput{
		Name:         "Renamed",
		Instructions: "be terse",
		Model:        "claude-sonnet-4-6",
		CustomEnv:    map[string]string{"ANTHROPIC_API_KEY": "sk-y"},
		CustomArgs:   []string{},
		MCPConfig:    map[string]any{},
	})
	require.NoError(t, err)
	require.Equal(t, "Renamed", updated.Name)
	require.Equal(t, "be terse", updated.Instructions)

	// Read back from DB and confirm jsonb roundtrip.
	got, err := agSvc.Get(ctx, ag.ID)
	require.NoError(t, err)
	var env map[string]string
	require.NoError(t, json.Unmarshal(got.CustomEnv, &env))
	require.Equal(t, "sk-y", env["ANTHROPIC_API_KEY"])
}

func TestAgent_Update_ViewerForbidden(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@updv", "O", "pwpw1234")
	viewer, _ := authSvc.Register(ctx, "v@updv", "V", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "updv")
	require.NoError(t, wsSvc.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w1", Name: "W",
	})

	_, err := agSvc.Update(ctx, viewer.ID, ag.ID, service.AgentInput{Name: "X"})
	require.ErrorIs(t, err, service.ErrForbidden)
}
```

Note: the new test imports `encoding/json` — add it to the imports block.

- [ ] **Step 2: Run test, confirm fail**

Run: `go test -tags=integration -run TestAgent_Update ./internal/service/`
Expected: FAIL — `agSvc.Update undefined`.

- [ ] **Step 3: Implement `Agent.Update`**

Append to `internal/service/agent.go`:

```go
// Update mutates everything except workspace_id / runtime_id / handle. The
// caller must be owner or editor in the agent's workspace.
func (a *Agent) Update(ctx context.Context, caller, agentID uuid.UUID, in AgentInput) (dbgen.Agent, error) {
	cur, err := a.q.GetAgent(ctx, agentID)
	if err != nil {
		return dbgen.Agent{}, err
	}
	if err := a.ws.requireRole(ctx, cur.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentArgs(in.CustomArgs); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentEnv(in.CustomEnv); err != nil {
		return dbgen.Agent{}, err
	}
	if in.CustomEnv == nil {
		in.CustomEnv = map[string]string{}
	}
	if in.CustomArgs == nil {
		in.CustomArgs = []string{}
	}
	if in.MCPConfig == nil {
		in.MCPConfig = map[string]any{}
	}
	envJSON, err := json.Marshal(in.CustomEnv)
	if err != nil {
		return dbgen.Agent{}, err
	}
	argsJSON, err := json.Marshal(in.CustomArgs)
	if err != nil {
		return dbgen.Agent{}, err
	}
	mcpJSON, err := json.Marshal(in.MCPConfig)
	if err != nil {
		return dbgen.Agent{}, err
	}
	return a.q.UpdateAgent(ctx, dbgen.UpdateAgentParams{
		ID:           agentID,
		Name:         in.Name,
		AvatarUrl:    textOrNull(in.AvatarURL),
		Description:  in.Description,
		Instructions: in.Instructions,
		Model:        textOrNull(in.Model),
		CustomEnv:    envJSON,
		CustomArgs:   argsJSON,
		McpConfig:    mcpJSON,
	})
}
```

- [ ] **Step 4: Run service test, confirm pass**

Run: `go test -tags=integration -run TestAgent_Update ./internal/service/`
Expected: PASS.

- [ ] **Step 5: Write the failing handler test**

Create `internal/handler/agent_crud_test.go` (mirrors the pattern from agent_jsonb_test.go; trimmed for brevity):

```go
//go:build integration

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func loginCookies(t *testing.T, srv *httptest.Server, email, pw string) []*http.Cookie {
	t.Helper()
	body := strings.NewReader(`{"email":"` + email + `","password":"` + pw + `"}`)
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/auth/login", body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	return resp.Cookies()
}

func TestAgent_GetAndPatch(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@gp", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "gp")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w1", Name: "Writer",
	})

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	agh := &handler.AgentHandler{Svc: agSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/agents/{agent_id}", agh.Get)
		r.Patch("/api/v1/agents/{agent_id}", agh.Patch)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "o@gp", "pwpw1234")

	// GET
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/agents/"+ag.ID.String(), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var got map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&got))
	require.Equal(t, "Writer", got["name"])

	// PATCH
	patchBody := `{"name":"Renamed","instructions":"be terse","custom_env":{"ANTHROPIC_API_KEY":"sk-y"},"custom_args":[],"mcp_config":{}}`
	preq, _ := http.NewRequest("PATCH", srv.URL+"/api/v1/agents/"+ag.ID.String(), bytes.NewReader([]byte(patchBody)))
	preq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		preq.AddCookie(c)
	}
	presp, err := http.DefaultClient.Do(preq)
	require.NoError(t, err)
	defer presp.Body.Close()
	require.Equal(t, http.StatusOK, presp.StatusCode)
	var updated map[string]any
	require.NoError(t, json.NewDecoder(presp.Body).Decode(&updated))
	require.Equal(t, "Renamed", updated["name"])
	env := updated["custom_env"].(map[string]any)
	require.Equal(t, "sk-y", env["ANTHROPIC_API_KEY"])
}
```

- [ ] **Step 6: Run test, confirm fail**

Run: `go test -tags=integration -run TestAgent_GetAndPatch ./internal/handler/`
Expected: FAIL — `agh.Get` / `agh.Patch` undefined.

- [ ] **Step 7: Implement handler `Get` and `Patch`**

Append to `internal/handler/agent.go`:

```go
type patchAgentReq struct {
	Name         *string            `json:"name"`
	AvatarURL    *string            `json:"avatar_url"`
	Description  *string            `json:"description"`
	Instructions *string            `json:"instructions"`
	Model        *string            `json:"model"`
	CustomEnv    *map[string]string `json:"custom_env"`
	CustomArgs   *[]string          `json:"custom_args"`
	MCPConfig    *map[string]any    `json:"mcp_config"`
}

func (h *AgentHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	ag, err := h.Svc.Get(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	// Auth: caller must be a member of the agent's workspace. Reuse ListByWorkspace's check.
	if _, err := h.Svc.ListByWorkspace(r.Context(), ag.WorkspaceID, caller); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, toAgentView(ag))
}

func (h *AgentHandler) Patch(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	var req patchAgentReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	cur, err := h.Svc.Get(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	// Decode current jsonb so unspecified fields are preserved.
	var curEnv map[string]string
	_ = json.Unmarshal(cur.CustomEnv, &curEnv)
	var curArgs []string
	_ = json.Unmarshal(cur.CustomArgs, &curArgs)
	var curMCP map[string]any
	_ = json.Unmarshal(cur.McpConfig, &curMCP)

	in := service.AgentInput{
		Name:         derefOr(req.Name, cur.Name),
		AvatarURL:    derefOr(req.AvatarURL, cur.AvatarUrl.String),
		Description:  derefOr(req.Description, cur.Description),
		Instructions: derefOr(req.Instructions, cur.Instructions),
		Model:        derefOr(req.Model, cur.Model.String),
		CustomEnv:    curEnv,
		CustomArgs:   curArgs,
		MCPConfig:    curMCP,
	}
	if req.CustomEnv != nil {
		in.CustomEnv = *req.CustomEnv
	}
	if req.CustomArgs != nil {
		in.CustomArgs = *req.CustomArgs
	}
	if req.MCPConfig != nil {
		in.MCPConfig = *req.MCPConfig
	}

	updated, err := h.Svc.Update(r.Context(), caller, id, in)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusOK, toAgentView(updated))
}

func derefOr(p *string, dflt string) string {
	if p == nil {
		return dflt
	}
	return *p
}
```

- [ ] **Step 8: Wire routes**

Edit `cmd/server/router.go`, in the authenticated group (around line 82), add:

```go
r.Get("/agents/{agent_id}", agh.Get)
r.Patch("/agents/{agent_id}", agh.Patch)
```

Edit `test/e2e/harness_test.go`, in the authenticated group (around line 112), add the same two lines.

- [ ] **Step 9: Run all agent tests, confirm pass**

Run: `go test -tags=integration ./internal/service/ ./internal/handler/`
Expected: PASS (all green).

- [ ] **Step 10: Commit**

```bash
git add internal/service/agent.go internal/service/agent_test.go internal/handler/agent.go internal/handler/agent_crud_test.go cmd/server/router.go test/e2e/harness_test.go
git commit -m "feat(agent): expose GET/PATCH /agents/{id} (#22)"
```

---

## Task 5: Decode `jsonb` columns in message responses (#24, #27)

**Files:**
- Modify: `internal/handler/jsonb.go` (add `MessageView`)
- Modify: `internal/handler/frontend_gaps.go` (Paged + legacy list)
- Modify: `internal/handler/message.go` (`List`, `Append` response)
- Test: `internal/handler/message_jsonb_test.go` (new)

- [ ] **Step 1: Add `MessageView` to jsonb.go**

Append to `internal/handler/jsonb.go`:

```go
// MessageView is the wire representation of a message — content and metadata
// are decoded so JSON clients see real objects, not base64 strings.
type MessageView struct {
	dbgen.Message
	Content  map[string]any `json:"content"`
	Metadata map[string]any `json:"metadata"`
}

func (m MessageView) MarshalJSON() ([]byte, error) {
	type alias struct {
		dbgen.Message
		Content  map[string]any `json:"content"`
		Metadata map[string]any `json:"metadata"`
	}
	emb := m.Message
	emb.Content = nil
	emb.Metadata = nil
	return json.Marshal(alias{Message: emb, Content: m.Content, Metadata: m.Metadata})
}

func toMessageView(m dbgen.Message) MessageView {
	v := MessageView{Message: m}
	if len(m.Content) > 0 {
		_ = json.Unmarshal(m.Content, &v.Content)
	}
	if v.Content == nil {
		v.Content = map[string]any{}
	}
	if len(m.Metadata) > 0 {
		_ = json.Unmarshal(m.Metadata, &v.Metadata)
	}
	if v.Metadata == nil {
		v.Metadata = map[string]any{}
	}
	return v
}

func toMessageViews(msgs []dbgen.Message) []MessageView {
	out := make([]MessageView, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, toMessageView(m))
	}
	return out
}
```

- [ ] **Step 2: Write the failing test**

Create `internal/handler/message_jsonb_test.go`:

```go
//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestMessages_ListReturnsDecodedContent(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	pjSvc := service.NewProject(pool, q, wsSvc)
	tkSvc := service.NewTask(pool, q, wsSvc, pjSvc)
	msgSvc := service.NewMessage(pool, q, wsSvc, agSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "m")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	p, _ := pjSvc.Create(ctx, owner.ID, w.ID, "P", "scope")
	tc, _ := tkSvc.Create(ctx, owner.ID, p.ID, "card", "todo")
	_, _, err := msgSvc.AppendUser(ctx, owner.ID, tc.ID, "hello world", nil)
	require.NoError(t, err)

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	mh := &handler.MessageHandler{Svc: msgSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/tasks/{task_id}/messages", mh.List)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "o@m", "pwpw1234")

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/tasks/"+tc.ID.String()+"/messages", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var body []map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Len(t, body, 1)
	content, ok := body[0]["content"].(map[string]any)
	require.True(t, ok, "content should be an object, got %T", body[0]["content"])
	require.Equal(t, "hello world", content["text"])
	_, ok = body[0]["metadata"].(map[string]any)
	require.True(t, ok, "metadata should be an object, got %T", body[0]["metadata"])

	// dbgen.Message.Seq is pgtype.Int4 — that's allowed to be {"Int32":0,"Valid":false}.
	// We're only asserting content + metadata here.
	_ = dbgen.Message{}
}
```

- [ ] **Step 3: Run test, confirm fail**

Run: `go test -tags=integration -run TestMessages_ListReturnsDecodedContent ./internal/handler/`
Expected: FAIL — `content` is base64 string, type assertion fails.

- [ ] **Step 4: Switch message handlers to view model**

Edit `internal/handler/message.go` (use Read first to find the exact line numbers). Find the `writeJSON(w, http.StatusOK, msgs)` call in `List` and change to:

```go
writeJSON(w, http.StatusOK, toMessageViews(msgs))
```

In `Append`, find the response that includes the message struct (likely `writeJSON(w, http.StatusCreated, map[string]any{"message": msg, ...})`) and change `msg` to `toMessageView(msg)`.

Edit `internal/handler/frontend_gaps.go`:

In `ListTaskMessagesPaged`, the legacy-list `writeJSON(w, http.StatusOK, out)` (line 292) becomes:

```go
writeJSON(w, http.StatusOK, toMessageViews(out))
```

The paged `writeJSON(w, http.StatusOK, MessagesPage{Messages: desc, NextCursor: nextCursor})` (line 340) becomes:

```go
writeJSON(w, http.StatusOK, MessagesPage{Messages: toMessageViews(desc), NextCursor: nextCursor})
```

And `MessagesPage`'s `Messages` field type changes from `[]dbgen.Message` to `[]MessageView`:

```go
type MessagesPage struct {
	Messages   []MessageView `json:"messages"`
	NextCursor string        `json:"next_cursor"`
}
```

- [ ] **Step 5: Run all handler tests, confirm pass**

Run: `go test -tags=integration ./internal/handler/`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/handler/jsonb.go internal/handler/message.go internal/handler/frontend_gaps.go internal/handler/message_jsonb_test.go
git commit -m "feat(messages): decode content/metadata jsonb before response (#24, #27)"
```

---

## Task 6: Unwrap `/me/pending-approvals` to bare array (#23)

**Files:**
- Modify: `internal/handler/frontend_gaps.go` (`MyPendingApprovals`)
- Modify: `docs/API.md` (note the shape change)
- Test: `internal/handler/pending_approvals_shape_test.go` (new)

`count_only=1` still returns `{count: N}` — that's a different shape on purpose. The default list mode flattens from `{count, items}` to `items[]`.

- [ ] **Step 1: Write the failing test**

Create `internal/handler/pending_approvals_shape_test.go`:

```go
//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestMyPendingApprovals_ReturnsBareArray(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	ctx := context.Background()

	u, _ := authSvc.Register(ctx, "p@a", "P", "pwpw1234")
	_, _ = wsSvc.Create(ctx, u.ID, "W", "pa")

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	gh := &handler.GapHandler{Pool: pool, WS: wsSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/me/pending-approvals", gh.MyPendingApprovals)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "p@a", "pwpw1234")

	// Default: bare array
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/me/pending-approvals", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	var arr []any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&arr), "default response must be a bare JSON array")
	require.Len(t, arr, 0)

	// count_only=1: still wrapped object
	req2, _ := http.NewRequest("GET", srv.URL+"/api/v1/me/pending-approvals?count_only=1", nil)
	for _, c := range cookies {
		req2.AddCookie(c)
	}
	resp2, err := http.DefaultClient.Do(req2)
	require.NoError(t, err)
	defer resp2.Body.Close()
	var obj map[string]any
	require.NoError(t, json.NewDecoder(resp2.Body).Decode(&obj))
	require.Equal(t, float64(0), obj["count"])
	_ = dbgen.Message{}
}
```

- [ ] **Step 2: Run test, confirm fail**

Run: `go test -tags=integration -run TestMyPendingApprovals_ReturnsBareArray ./internal/handler/`
Expected: FAIL — default response decodes as `{count, items}`, not `[]`.

- [ ] **Step 3: Change handler to bare array**

In `internal/handler/frontend_gaps.go`, find the final `writeJSON` in `MyPendingApprovals` (line 245):

```go
writeJSON(w, http.StatusOK, map[string]any{
	"count": len(items),
	"items": items,
})
```

Replace with:

```go
writeJSON(w, http.StatusOK, items)
```

- [ ] **Step 4: Run test, confirm pass**

Run: `go test -tags=integration -run TestMyPendingApprovals_ReturnsBareArray ./internal/handler/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/handler/frontend_gaps.go internal/handler/pending_approvals_shape_test.go
git commit -m "fix(approvals): /me/pending-approvals returns bare array (#23)"
```

---

## Task 7: Add `GET /tasks/{id}/runs` (#26)

**Files:**
- Create: `internal/handler/runs.go`
- Modify: `cmd/server/router.go` (wire route)
- Modify: `test/e2e/harness_test.go` (wire route)
- Test: `internal/handler/runs_test.go` (new)

- [ ] **Step 1: Write the failing test**

Create `internal/handler/runs_test.go`:

```go
//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestTasks_ListRuns(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	pjSvc := service.NewProject(pool, q, wsSvc)
	tkSvc := service.NewTask(pool, q, wsSvc, pjSvc)
	msgSvc := service.NewMessage(pool, q, wsSvc, agSvc)
	runSvc := service.NewRun(pool, q)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@r", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "rl")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w", Name: "W",
	})
	p, _ := pjSvc.Create(ctx, owner.ID, w.ID, "P", "rl-scope")
	tc, _ := tkSvc.Create(ctx, owner.ID, p.ID, "card", "todo")
	_, _, err := msgSvc.AppendUser(ctx, owner.ID, tc.ID, "@w hi", []string{ag.ID.String()})
	require.NoError(t, err)

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	gh := &handler.GapHandler{Pool: pool, WS: wsSvc}
	rh := &handler.RunsHandler{Svc: runSvc, Gap: gh}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/tasks/{task_id}/runs", rh.List)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "o@r", "pwpw1234")

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/tasks/"+tc.ID.String()+"/runs", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var body []map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Len(t, body, 1)
	require.Equal(t, ag.ID.String(), body[0]["agent_id"])
	require.Equal(t, "pending", body[0]["status"])
	_ = dbgen.AgentTaskQueue{}
}
```

- [ ] **Step 2: Run test, confirm fail**

Run: `go test -tags=integration -run TestTasks_ListRuns ./internal/handler/`
Expected: FAIL — `RunsHandler` undefined.

- [ ] **Step 3: Implement the handler**

Create `internal/handler/runs.go`:

```go
package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type RunsHandler struct {
	Svc *service.Run
	Gap *GapHandler // reused for task→workspace member check
}

func (h *RunsHandler) List(w http.ResponseWriter, r *http.Request) {
	taskID, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Gap.assertTaskMember(r, taskID, caller); err != nil {
		writeAuthErr(w, err)
		return
	}
	rows, err := h.Svc.ListByCard(r.Context(), taskID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if rows == nil {
		rows = []dbgenAgentTaskQueueAlias{}
	}
	writeJSON(w, http.StatusOK, rows)
}

// dbgenAgentTaskQueueAlias keeps the nil-slice fallback above from
// importing dbgen at the top of this file.
type dbgenAgentTaskQueueAlias = struct {
	// intentionally empty — placeholder; the actual rows have full shape.
}
```

Self-correction: that nil-slice trick is ugly. Replace the function body with:

```go
func (h *RunsHandler) List(w http.ResponseWriter, r *http.Request) {
	taskID, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Gap.assertTaskMember(r, taskID, caller); err != nil {
		writeAuthErr(w, err)
		return
	}
	rows, err := h.Svc.ListByCard(r.Context(), taskID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if rows == nil {
		rows = []dbgen.AgentTaskQueue{}
	}
	writeJSON(w, http.StatusOK, rows)
}
```

And update the imports to include `dbgen "github.com/zhangtema/brainrot/pkg/db/generated"`. Remove the alias struct.

Note: `assertTaskMember` is lowercase. Export it. In `internal/handler/frontend_gaps.go`, rename `assertTaskMember` → `AssertTaskMember`. Update its call sites in the same file (`h.assertTaskMember` → `h.AssertTaskMember`, three places).

- [ ] **Step 4: Wire routes**

In `cmd/server/router.go`, add inside the authenticated group:

```go
r.Get("/tasks/{task_id}/runs", (&handler.RunsHandler{Svc: d.Run, Gap: gh}).List)
```

In `test/e2e/harness_test.go`, add the same with the harness-scoped `runS` and a `gh := &handler.GapHandler{Pool: pool, WS: wsS}` (the harness currently doesn't construct one — add it just above the route block).

- [ ] **Step 5: Run test, confirm pass**

Run: `go test -tags=integration -run TestTasks_ListRuns ./internal/handler/`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add internal/handler/runs.go internal/handler/frontend_gaps.go internal/handler/runs_test.go cmd/server/router.go test/e2e/harness_test.go
git commit -m "feat(tasks): expose GET /tasks/{id}/runs (#26)"
```

---

## Task 8: Add `GET /workspaces/{ws}/members` (#20 part 1)

**Files:**
- Modify: `internal/service/workspace.go` (add `ListMembers`)
- Create: `internal/handler/member.go`
- Modify: `cmd/server/router.go`
- Modify: `test/e2e/harness_test.go`
- Test: `internal/service/workspace_test.go`, `internal/handler/member_test.go`

The `ListMembers` sqlc query already exists. Service + handler are thin.

- [ ] **Step 1: Write the failing service test**

Append to `internal/service/workspace_test.go`:

```go
func TestWorkspace_ListMembers(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "lm-o@x", "O", "pwpw1234")
	editor, _ := auth.Register(ctx, "lm-e@x", "E", "pwpw1234")
	outsider, _ := auth.Register(ctx, "lm-out@x", "X", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "lm")
	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	// Owner sees all members
	members, err := ws.ListMembers(ctx, w.ID, owner.ID)
	require.NoError(t, err)
	require.Len(t, members, 2)

	// Outsider gets forbidden
	_, err = ws.ListMembers(ctx, w.ID, outsider.ID)
	require.ErrorIs(t, err, service.ErrForbidden)
}
```

- [ ] **Step 2: Run test, confirm fail**

Run: `go test -tags=integration -run TestWorkspace_ListMembers ./internal/service/`
Expected: FAIL — `ws.ListMembers undefined`.

- [ ] **Step 3: Add service method**

Append to `internal/service/workspace.go`:

```go
func (s *Workspace) ListMembers(ctx context.Context, wsID, caller uuid.UUID) ([]dbgen.ListMembersRow, error) {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	return s.q.ListMembers(ctx, wsID)
}
```

- [ ] **Step 4: Run test, confirm pass**

Run: `go test -tags=integration -run TestWorkspace_ListMembers ./internal/service/`
Expected: PASS.

- [ ] **Step 5: Create `MemberHandler`**

Create `internal/handler/member.go`:

```go
package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type MemberHandler struct {
	Svc *service.Workspace
}

func (h *MemberHandler) List(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.ListMembers(r.Context(), wsID, caller)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	if rows == nil {
		rows = []dbgen.ListMembersRow{}
	}
	writeJSON(w, http.StatusOK, rows)
}

type patchRoleReq struct {
	Role string `json:"role"`
}

func (h *MemberHandler) UpdateRole(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	uid, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		http.Error(w, "bad user_id", http.StatusBadRequest)
		return
	}
	var req patchRoleReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.UpdateMemberRole(r.Context(), wsID, uid, caller, req.Role); err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *MemberHandler) Remove(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	uid, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		http.Error(w, "bad user_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.RemoveMember(r.Context(), wsID, uid, caller); err != nil {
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

- [ ] **Step 6: Wire routes**

In `cmd/server/router.go`, add inside the authenticated group:

```go
r.Get("/workspaces/{ws_id}/members", (&handler.MemberHandler{Svc: d.Workspace}).List)
r.Patch("/workspaces/{ws_id}/members/{user_id}", (&handler.MemberHandler{Svc: d.Workspace}).UpdateRole)
r.Delete("/workspaces/{ws_id}/members/{user_id}", (&handler.MemberHandler{Svc: d.Workspace}).Remove)
```

In `test/e2e/harness_test.go`, add the same three lines bound to `wsS`.

- [ ] **Step 7: Write a handler smoke test**

Create `internal/handler/member_test.go`:

```go
//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestMembers_ListUpdateRemove(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "om@x", "O", "pwpw1234")
	editor, _ := authSvc.Register(ctx, "em@x", "E", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "memh")
	require.NoError(t, wsSvc.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	mh := &handler.MemberHandler{Svc: wsSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/workspaces/{ws_id}/members", mh.List)
		r.Patch("/api/v1/workspaces/{ws_id}/members/{user_id}", mh.UpdateRole)
		r.Delete("/api/v1/workspaces/{ws_id}/members/{user_id}", mh.Remove)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "om@x", "pwpw1234")

	// List
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/members", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, _ := http.DefaultClient.Do(req)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var body []map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Len(t, body, 2)

	// Update role: editor → viewer
	preq, _ := http.NewRequest("PATCH",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/members/"+editor.ID.String(),
		strings.NewReader(`{"role":"viewer"}`))
	preq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		preq.AddCookie(c)
	}
	presp, _ := http.DefaultClient.Do(preq)
	defer presp.Body.Close()
	require.Equal(t, http.StatusNoContent, presp.StatusCode)

	// Remove editor
	dreq, _ := http.NewRequest("DELETE",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/members/"+editor.ID.String(),
		nil)
	for _, c := range cookies {
		dreq.AddCookie(c)
	}
	dresp, _ := http.DefaultClient.Do(dreq)
	defer dresp.Body.Close()
	require.Equal(t, http.StatusNoContent, dresp.StatusCode)
}
```

- [ ] **Step 8: Run tests, confirm pass**

Run: `go test -tags=integration ./internal/service/ ./internal/handler/`
Expected: PASS.

- [ ] **Step 9: Commit**

```bash
git add internal/service/workspace.go internal/service/workspace_test.go internal/handler/member.go internal/handler/member_test.go cmd/server/router.go test/e2e/harness_test.go
git commit -m "feat(workspace): expose members list/update/remove (#20)"
```

---

## Task 9: Add invite-by-email (#19)

**Files:**
- Modify: `internal/service/workspace.go` (add `InviteByEmail`)
- Create: `internal/handler/invitation.go`
- Modify: `cmd/server/router.go`
- Modify: `test/e2e/harness_test.go`
- Test: `internal/service/workspace_test.go`, `internal/handler/invitation_test.go`

**Decision (the spec leaves invitation flow open):** v1 does **not** add a separate `invitation` table with accept/decline. Instead, `POST /workspaces/{ws}/invitations { email, role }` looks up the user by email and adds them directly as a member. If no user exists with that email, return `404 Not Found` with a message guiding the caller to ask the user to register first. The endpoint is named `invitations` (not `members`) so we can swap in real invitation flow later without breaking the URL.

This is a deliberate scope cut. The frontend can ship the email-input UI; a future task adds the invitation table when product wants pending invites.

- [ ] **Step 1: Write the failing service test**

Append to `internal/service/workspace_test.go`:

```go
func TestWorkspace_InviteByEmail_ExistingUserAddedAsMember(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "inv-o@x", "O", "pwpw1234")
	target, _ := auth.Register(ctx, "inv-t@x", "T", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "inv")

	require.NoError(t, ws.InviteByEmail(ctx, w.ID, owner.ID, "inv-t@x", service.RoleEditor))

	role, err := ws.RoleFor(ctx, w.ID, target.ID)
	require.NoError(t, err)
	require.Equal(t, service.RoleEditor, role)
}

func TestWorkspace_InviteByEmail_UnknownEmailReturnsNotFound(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "inv-o2@x", "O", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "inv2")

	err := ws.InviteByEmail(ctx, w.ID, owner.ID, "ghost@nowhere", service.RoleEditor)
	require.ErrorIs(t, err, service.ErrUserNotFound)
}

func TestWorkspace_InviteByEmail_NonOwnerForbidden(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "inv-o3@x", "O", "pwpw1234")
	editor, _ := auth.Register(ctx, "inv-e3@x", "E", "pwpw1234")
	auth.Register(ctx, "inv-t3@x", "T", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "inv3")
	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	err := ws.InviteByEmail(ctx, w.ID, editor.ID, "inv-t3@x", service.RoleEditor)
	require.ErrorIs(t, err, service.ErrForbidden)
}
```

- [ ] **Step 2: Run test, confirm fail**

Run: `go test -tags=integration -run TestWorkspace_InviteByEmail ./internal/service/`
Expected: FAIL — `ws.InviteByEmail` and `service.ErrUserNotFound` undefined.

- [ ] **Step 3: Add `ErrUserNotFound` + `InviteByEmail`**

Edit `internal/service/workspace.go`. Add to the `var ( ... )` block at the top:

```go
ErrUserNotFound = errors.New("user: not found")
```

Append the method (uses existing `GetUserByEmail` sqlc query):

```go
// InviteByEmail looks up a user by email and adds them as a member with the
// given role. v1 has no separate invitation/pending state — if the user
// doesn't exist, the caller gets ErrUserNotFound and must ask the user to
// register first. Owner-only.
func (s *Workspace) InviteByEmail(ctx context.Context, wsID, caller uuid.UUID, email, role string) error {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return err
	}
	if role != RoleOwner && role != RoleEditor && role != RoleViewer {
		return ErrInvalidArg
	}
	u, err := s.q.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		return err
	}
	return s.q.AddMember(ctx, dbgen.AddMemberParams{
		WorkspaceID: wsID, UserID: u.ID, Role: role,
	})
}
```

- [ ] **Step 4: Run service tests, confirm pass**

Run: `go test -tags=integration -run TestWorkspace_InviteByEmail ./internal/service/`
Expected: PASS.

- [ ] **Step 5: Create `InvitationHandler`**

Create `internal/handler/invitation.go`:

```go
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

type InvitationHandler struct {
	Svc *service.Workspace
}

type inviteReq struct {
	Email string `json:"email"`
	Role  string `json:"role"`
}

func (h *InvitationHandler) Invite(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req inviteReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Email == "" {
		http.Error(w, "email required", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.InviteByEmail(r.Context(), wsID, caller, req.Email, req.Role); err != nil {
		switch {
		case errors.Is(err, service.ErrForbidden):
			http.Error(w, err.Error(), http.StatusForbidden)
		case errors.Is(err, service.ErrUserNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		default:
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

- [ ] **Step 6: Wire route**

In `cmd/server/router.go`, in the authenticated group:

```go
r.Post("/workspaces/{ws_id}/invitations", (&handler.InvitationHandler{Svc: d.Workspace}).Invite)
```

Same in `test/e2e/harness_test.go` (bound to `wsS`).

- [ ] **Step 7: Write handler test**

Create `internal/handler/invitation_test.go`:

```go
//go:build integration

package handler_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestInvitations_InviteAndUnknown(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "ih-o@x", "O", "pwpw1234")
	target, _ := authSvc.Register(ctx, "ih-t@x", "T", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "ih")

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	ih := &handler.InvitationHandler{Svc: wsSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Post("/api/v1/workspaces/{ws_id}/invitations", ih.Invite)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "ih-o@x", "pwpw1234")

	// Existing user → 204 + actually added
	req, _ := http.NewRequest("POST",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/invitations",
		strings.NewReader(`{"email":"ih-t@x","role":"editor"}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, _ := http.DefaultClient.Do(req)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	role, err := wsSvc.RoleFor(ctx, w.ID, target.ID)
	require.NoError(t, err)
	require.Equal(t, service.RoleEditor, role)

	// Unknown email → 404
	req2, _ := http.NewRequest("POST",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/invitations",
		strings.NewReader(`{"email":"ghost@nowhere","role":"editor"}`))
	req2.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req2.AddCookie(c)
	}
	resp2, _ := http.DefaultClient.Do(req2)
	defer resp2.Body.Close()
	require.Equal(t, http.StatusNotFound, resp2.StatusCode)
}
```

- [ ] **Step 8: Run test, confirm pass**

Run: `go test -tags=integration -run TestInvitations ./internal/handler/`
Expected: PASS.

- [ ] **Step 9: Commit**

```bash
git add internal/service/workspace.go internal/service/workspace_test.go internal/handler/invitation.go internal/handler/invitation_test.go cmd/server/router.go test/e2e/harness_test.go
git commit -m "feat(workspace): invite member by email (#19)"
```

---

## Task 10: Add `PATCH /workspaces/{ws}` (name/slug) (#20 part 2)

**Files:**
- Modify: `pkg/db/queries/workspaces.sql` (add `UpdateWorkspace`)
- Modify: `internal/service/workspace.go` (add `Update`)
- Modify: `internal/handler/workspace.go` (add `Patch`)
- Modify: `cmd/server/router.go` (route)
- Modify: `test/e2e/harness_test.go`
- Test: `internal/service/workspace_test.go`, `internal/handler/workspace_patch_test.go`

- [ ] **Step 1: Add SQL query**

Append to `pkg/db/queries/workspaces.sql`:

```sql
-- name: UpdateWorkspace :one
UPDATE workspace
   SET name = COALESCE(sqlc.narg('name')::text, name),
       slug = COALESCE(sqlc.narg('slug')::text, slug),
       updated_at = now()
 WHERE id = $1
RETURNING *;
```

- [ ] **Step 2: Regenerate sqlc**

Run: `sqlc generate`

- [ ] **Step 3: Write failing test**

Append to `internal/service/workspace_test.go`:

```go
func TestWorkspace_Update_NameAndSlug(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "up-o@x", "O", "pwpw1234")
	editor, _ := auth.Register(ctx, "up-e@x", "E", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "Old", "old-slug")
	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	newName := "Renamed"
	updated, err := ws.Update(ctx, w.ID, owner.ID, &newName, nil)
	require.NoError(t, err)
	require.Equal(t, "Renamed", updated.Name)
	require.Equal(t, "old-slug", updated.Slug)

	// Editor (non-owner) cannot rename
	_, err = ws.Update(ctx, w.ID, editor.ID, &newName, nil)
	require.ErrorIs(t, err, service.ErrForbidden)
}
```

- [ ] **Step 4: Run test, confirm fail**

Run: `go test -tags=integration -run TestWorkspace_Update_NameAndSlug ./internal/service/`
Expected: FAIL — `ws.Update undefined`.

- [ ] **Step 5: Implement service method**

Append to `internal/service/workspace.go`:

```go
// Update mutates name and/or slug. Owner-only. Passing nil for a field leaves
// it unchanged. Returns the updated row.
func (s *Workspace) Update(ctx context.Context, wsID, caller uuid.UUID, name, slug *string) (dbgen.Workspace, error) {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return dbgen.Workspace{}, err
	}
	var nameArg, slugArg pgtype.Text
	if name != nil {
		nameArg = pgtype.Text{String: *name, Valid: true}
	}
	if slug != nil {
		slugArg = pgtype.Text{String: *slug, Valid: true}
	}
	row, err := s.q.UpdateWorkspace(ctx, dbgen.UpdateWorkspaceParams{
		ID:   wsID,
		Name: nameArg,
		Slug: slugArg,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbgen.Workspace{}, errors.New("workspace slug already taken")
		}
		return dbgen.Workspace{}, err
	}
	return row, nil
}
```

Note: `pgtype` import must be added — append to imports: `"github.com/jackc/pgx/v5/pgtype"`.

- [ ] **Step 6: Run test, confirm pass**

Run: `go test -tags=integration -run TestWorkspace_Update_NameAndSlug ./internal/service/`
Expected: PASS.

- [ ] **Step 7: Add handler `Patch`**

Append to `internal/handler/workspace.go`:

```go
type patchWorkspaceReq struct {
	Name *string `json:"name"`
	Slug *string `json:"slug"`
}

func (h *WorkspaceHandler) Patch(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req patchWorkspaceReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	ws, err := h.Svc.Update(r.Context(), wsID, caller, req.Name, req.Slug)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}
```

- [ ] **Step 8: Wire route**

In `cmd/server/router.go`, in the authenticated group:

```go
r.Patch("/workspaces/{ws_id}", wh.Patch)
```

Same in `test/e2e/harness_test.go`.

- [ ] **Step 9: Run everything, confirm pass**

Run: `go test -tags=integration ./internal/service/ ./internal/handler/`
Expected: PASS.

- [ ] **Step 10: Commit**

```bash
git add pkg/db/queries/workspaces.sql pkg/db/generated/workspaces.sql.go internal/service/workspace.go internal/service/workspace_test.go internal/handler/workspace.go cmd/server/router.go test/e2e/harness_test.go
git commit -m "feat(workspace): PATCH /workspaces/{id} for name/slug (#20)"
```

---

## Task 11: Final sweep — run everything

**Decision on archive:** the spec lists `POST /workspaces/{ws}/archive` as a need. v1 explicitly defers it — it requires a soft-delete column and downstream filtering everywhere `workspace` appears (project listings, runtime listings, etc.). Out of scope for this plan; add as a future BACKEND_GAP item.

- [ ] **Step 1: Run the full integration suite**

Run: `go test -tags=integration ./...`
Expected: PASS.

- [ ] **Step 2: Run the full e2e suite**

Run: `go test -tags=e2e ./test/e2e/...`
Expected: PASS.

- [ ] **Step 3: Run both tag sets together (sanity)**

Run: `go test -tags='integration e2e' ./...`
Expected: PASS.

- [ ] **Step 4: Update BACKEND_GAPS doc**

The doc lives in the frontend repo (`D:\brainrot_frontend\docs\BACKEND_GAPS.md`) and is not editable from this worktree. Instead, write a short summary file in this repo for cross-linking:

Append to `docs/superpowers/plans/2026-05-18-fix-backend-gaps.md` (this file) under a new section:

```markdown
## Outcomes (post-execution)

| Gap | Status |
|----|----|
| #19 invite-by-email | ✅ `POST /workspaces/{ws}/invitations` (existing-user only; pending-invite table deferred) |
| #20 member CRUD + ws PATCH | ✅ `GET/PATCH/DELETE /members*`, `PATCH /workspaces/{ws}`; archive deferred |
| #21 agent jsonb base64 | ✅ `AgentView` decodes custom_env / custom_args / mcp_config |
| #22 agent CRUD | ✅ `GET /agents/{id}`, `PATCH /agents/{id}` |
| #23 pending-approvals shape | ✅ default returns bare array; `?count_only=1` keeps `{count}` |
| #24 message jsonb base64 | ✅ `MessageView` decodes content / metadata |
| #25 runtime online lag | ✅ WS connect/disconnect flips online directly |
| #26 task runs list | ✅ `GET /tasks/{id}/runs` |
| #27 message.text location | ✅ resolved via #24 (clients read `content.text`) |
```

- [ ] **Step 5: Commit + final push**

```bash
git add docs/superpowers/plans/2026-05-18-fix-backend-gaps.md
git commit -m "docs: log backend-gaps cleanup outcomes"
```

Do NOT push to remote — wait for code review.

---

## Self-Review

**1. Spec coverage**

| Gap | Task |
|----|----|
| #19 invite-by-email | Task 9 |
| #20 member CRUD | Task 8 |
| #20 PATCH workspace | Task 10 |
| #20 archive workspace | Deferred (Task 11 decision) |
| #21 agent jsonb | Task 3 |
| #22 agent GET/PATCH | Task 4 |
| #23 pending-approvals shape | Task 6 |
| #24 message jsonb | Task 5 |
| #25 runtime online lag | Tasks 1 + 2 |
| #26 task runs list | Task 7 |
| #27 message.text | Subsumed by Task 5 |

**2. Placeholder scan:** no TBDs. The one self-correction in Task 7 (the alias struct trick) is replaced inline with the correct version.

**3. Type consistency:** `AgentView` and `MessageView` follow the same embedding pattern. `service.AgentInput` is reused for both Create and Update — same shape. `Workspace.Update` takes `*string` pointers consistently with the request struct. `ErrUserNotFound` added once and used in both service test and handler. The unexported→exported rename (`assertTaskMember` → `AssertTaskMember`) in Task 7 is flagged with its three call sites.

**4. Risks called out:**
- Task 3's `MarshalJSON` shadowing may collide with the embedded struct's tags; fallback to flat struct documented.
- Task 7 renames an unexported method on `GapHandler` — three call sites in `frontend_gaps.go` listed.
- Task 9 deliberately ships invitations as direct-add (no pending state) — flagged as a scope cut.
- Task 11 defers `POST /workspaces/{ws}/archive` — flagged as a follow-up gap.
