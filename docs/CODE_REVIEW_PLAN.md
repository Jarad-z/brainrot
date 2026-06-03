# Code Review PLAN — `github.com/zhangtema/brainrot` backend

> Execution plan derived from `docs/CODE_REVIEW_SPEC.md`. Each work item is independently shippable and committable: **implement one, test one, commit one**. Items are ordered by (a) severity, (b) dependency, (c) blast radius. Spec IDs (SEC-/CB-/TEST-/DOC-/WIP-/IMP-) map 1:1 to the SPEC entries.

---

## Implementation Standards

These apply to **every** item in this plan. An item is not "done" until all of these hold for it.

### Verification gate (run after each item, before its commit)

Run, in this order, from inside `D:/brainrot-workspace/backend`:

```bash
go vet ./...
go build ./...
go test -short ./...
```

All three must exit 0. **Do not pass `-race`** — there is no gcc toolchain on this machine and `-race` will fail to link.

For any item that touches `internal/service/*` or `internal/handler/*` business logic (i.e. behavioral changes), the `-short` gate is **not sufficient on its own** (this is exactly TEST-1). When Docker Postgres is up on host port **5433**, also run the relevant integration tests:

```bash
go test -tags=integration ./internal/service/...      # service-layer changes
go test -tags=integration ./internal/handler/...      # handler-layer changes
go test -tags=integration -run TestName ./internal/... # targeted
```

DB connection for integration: `postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable`. The server does **not** auto-migrate; before the first integration run after any migration change, run `./scripts/migrate.sh up` (on Windows, `golang-migrate` file URLs must use opaque form: `file:D:/path/to/migrations`).

### Test expectations

- Every **behavioral** change writes or extends an automated test that fails before the change and passes after.
- Pure-function changes get `-short` unit tests (no DB). Service/handler flow changes get `//go:build integration` tests (testcontainers Postgres). Match the existing tag of the file you are extending.
- A test that asserts only "a thing happened" (e.g. `GreaterOrEqual(count, 1)`) is not acceptable where the subject-under-test demands an exact outcome — assert the exact post-state (see TEST-3).
- When fixing a bug masked by a wrong fixture (CB-1), the fixture must be corrected to the **real wire shape** and a **positive** assertion added on the corrected behavior, not just "no error".

### Commit convention

- Conventional Commits: `<type>: <description>` where type ∈ `feat|fix|refactor|docs|test|chore|perf|ci`. No Claude attribution footer (disabled globally).
- **One logical item per commit.** Do not batch two work items into one commit. Commit only on a green gate.
- If an item adds a migration or a new SQL query, call it out in the commit body and note that `./scripts/migrate.sh up` is required for anyone pulling the branch.
- Per `backend/CLAUDE.md`: run the **code-reviewer** agent on the diff and address CRITICAL/HIGH findings before committing.

### Repo-specific conventions discovered during review (must be honored)

- **Daemon agent-message wire shape.** The daemon stores every agent message as `{"type": ev.Type, "payload": string(ev.Payload)}` (`internal/daemon/runner.go:112-115`). The text for an `assistant_text` event is a **stringified JSON nested under `payload`**: `{"type":"assistant_text","payload":"{\"text\":\"...\"}"}`. There is **no top-level `text` key** on any real daemon message. Any code or test that reads agent message content must decode this two-level shape. This is a load-bearing wire rule, not a normalization candidate.
- **sqlc is the source of truth for DB code.** Edit `pkg/db/queries/*.sql`, then regenerate via sqlc (config `sqlc.yaml`, output `pkg/db/generated`). **Never hand-edit `pkg/db/generated/*`** — but the generated mirror must stay in sync with the `.sql` source (don't forget to regenerate).
- **Error-propagation style.** Services return typed sentinel errors (`service.ErrForbidden` from `requireRole`/workspace.go) and handlers map them to HTTP codes (`errors.Is(err, service.ErrForbidden) → 403`, see `handler/agent.go`, `handler/artifact.go`). New handlers must follow this, not blanket-map everything to 400.
- **Callback best-effort discipline.** `triggerCrossCardCallback` (and its manual twin `FireManualCallback`) must **never fail run completion** — error paths swallow and return. This control-flow decision stays; only add observability (logging), never propagate.
- **RBAC layering.** RBAC lives in the service layer via `s.ws.requireRole(ctx, wsID, caller, role)`. Daemon endpoints authenticate via `middleware.RequireRuntime` and must bind the resource to `middleware.RuntimeFromCtx(ctx)` — the daemon read paths already do this (`Artifact.GetForDaemon`, `Asset.GetForDaemon`, `GetPluginVersionBlobForRuntime`); write paths are the gap (SEC-1).
- **Cross-platform daemon code.** Any new daemon file touching FS/process behavior needs both `_unix.go` and `_windows.go` variants kept in sync.
- **WebSocket context.** Never pass `r.Context()` into WS pump goroutines (it's canceled when the HTTP handler returns) — use a hub/connection-lifetime context.

---

## Work Items

Ordered for execution. Severity in brackets. Items marked **(blocks X)** are dependencies of a later item.

---

### Item 1 — Bind daemon run-write endpoints to the calling runtime (SEC-1) [high]

- **Spec ID:** SEC-1 (`daemon-run-write-endpoints-missing-ownership-authz`)
- **Files touched:**
  - `pkg/db/queries/queue.sql` (new query) → regen `pkg/db/generated/queue.sql.go`
  - `internal/service/run.go` (`AppendAgentMessage`, `Complete`), `internal/service/artifact.go` (`UploadFromDaemon`), `internal/service/approval.go` (`Request`)
  - `internal/handler/daemon.go:96-194` (thread runtime identity if signatures change)
  - new/extended integration test in `internal/service/` or `internal/handler/`
- **Concrete change:** Add a sqlc query `GetRunForRuntime` mirroring `GetPluginVersionForRuntime`: `SELECT * FROM agent_task_queue WHERE id = $1 AND runtime_id = $2` (returns `ErrNoRows` on mismatch). In each of the four daemon write service methods (`Run.AppendAgentMessage`, `Run.Complete`, `Artifact.UploadFromDaemon`, `Approval.Request`), read `middleware.RuntimeFromCtx(ctx)` (thread it through from the handler if the service does not already receive it) and look up the run via `GetRunForRuntime(runID, rt.ID)` instead of the unscoped `GetRun(ctx, runID)`. On no-match, return an error that the handler maps to **404** (preferred, to avoid a run-id oracle). Enforce **before** any mutation so no message/status/artifact/approval row is written and no `triggerCrossCardCallback` side effect fires. Tightest check is `run.RuntimeID == rt.ID`; at minimum `run.WorkspaceID == rt.WorkspaceID`.
- **Test/verification:** Integration tests proving: (a) a runtime from workspace B calling each of the four endpoints for a workspace-A run is rejected with **no DB mutation** (assert no new message/status change/artifact/approval row); (b) a viewer-registered runtime cannot forge a message/complete/artifact/approval on a run it does not own. Run `go test -tags=integration ./internal/service/...` and `./internal/handler/...`.
- **Acceptance criteria (DoD):**
  - All four write paths reject when the run is not owned by the calling runtime; rejection returns 403/404 with zero mutation and zero callback side effect.
  - The new query is sqlc-generated (not hand-edited) and the generated mirror is in sync.
  - The two integration tests in the spec pass; gate green.

---

### Item 2 — Split the WebSocket upgraders and origin-check the browser hub (SEC-2) [medium]

- **Spec ID:** SEC-2 (`browser-ws-checkorigin-true-cswsh`)
- **Files touched:** `internal/handler/browser_ws.go:12-14`, `internal/handler/daemon_ws.go:34`; likely a small config/env addition for the allowlist
- **Concrete change:** Give the browser hub its **own** `websocket.Upgrader` whose `CheckOrigin` validates `r.Header.Get("Origin")` against a configured allowlist (dev `http://localhost:3000`/`:3001`/`:3011` plus the prod origin; sourced from config/env, not hardcoded inline). Reject (refuse upgrade) on missing or non-allowlisted Origin. Give the daemon WS hub a **separate** upgrader struct (it may keep a permissive `CheckOrigin` since it authenticates via `X-Runtime-Id`/`X-Runtime-Secret` headers, not cookies). The two are no longer the same package-level `var`.
- **Test/verification:** A test asserts a `/ws` handshake with a foreign `Origin` is rejected and one with an allowlisted `Origin` succeeds. (Can be a handler-level test driving the upgrader's `CheckOrigin`, or an integration test of the upgrade.)
- **Acceptance criteria (DoD):**
  - Browser and daemon upgraders are distinct structs; the browser one enforces an Origin allowlist.
  - Foreign-Origin `/ws` handshake refused; allowlisted-Origin handshake accepted; daemon WS unaffected.
  - CSWSH protection no longer depends solely on `SameSite=Lax`. Gate green.

---

### Item 3 — Fix `GetLastAssistantTextForRun` to select the last `assistant_text` and extract nested text (CB-2) **(blocks Item 4)** [medium]

- **Spec ID:** CB-2 (`lastassistanttext-no-type-filter`)
- **Files touched:** `pkg/db/queries/messages.sql:61-65` → regen `pkg/db/generated/messages.sql.go`
- **Concrete change:** Constrain the query to `content->>'type' = 'assistant_text'` and return the last such row, extracting the nested text. Current:
  ```sql
  SELECT content FROM message
   WHERE task_run_id = $1 AND role = 'agent'
   ORDER BY seq DESC NULLS LAST, created_at DESC LIMIT 1;
  ```
  Target: filter `AND content->>'type' = 'assistant_text'` and return the nested text directly via `(content->>'payload')::jsonb->>'text'` (coordinate the exact returned shape with Item 4's decode — return either the nested text string or the `content` row, but pick one and make Item 4 consistent with it). Regenerate via sqlc.
- **Test/verification:** Extend an integration test (the callback/jeff-wake suite) so a run whose **final** daemon event is a `result`/`tool_result` still yields the agent's last `assistant_text` content, not the trailing frame. Use the **real** `{type, payload-stringified-json}` wire shape in fixtures.
- **Acceptance criteria (DoD):**
  - Query + regenerated `messages.sql.go` constrain to `assistant_text` and return the nested text.
  - For a `result`-terminated run, the query returns the last `assistant_text`, not the trailing frame.
  - Generated file is sqlc-regenerated and in sync. Gate green (integration run required).

---

### Item 4 — Decode the two-level wire shape in both callback builders (CB-1) [high]

- **Spec ID:** CB-1 (`callback-lasttext-wire-shape-mismatch`)
- **Files touched:** `internal/service/callback.go:107-117` (auto `triggerCrossCardCallback`), `internal/service/task.go:239-249` (manual `FireManualCallback`); test fixtures in `callback_trigger_test.go`, `jeff_wake_test.go`, `task_callback_test.go`
- **Depends on:** Item 3 (CB-2) — both must land for the feature to actually work. Do Item 3 first so the query returns an `assistant_text` row; then fix the decode here. (If Item 3 returns the already-extracted nested text, this item simplifies to consuming that directly; if it returns the raw `content`, this item does the two-level decode: read `content.payload` as a string, then `json.Unmarshal` that string into `{ Text string }`.)
- **Concrete change:** Replace the broken `struct{ Text string \`json:"text"\` }` decode (which reads a non-existent top-level `text`) in **both** `triggerCrossCardCallback` and `FireManualCallback` with a decode consistent with Item 3's return shape. The fix must be robust to `result`-terminated runs (extraction targets the last `assistant_text`, per Item 3).
- **Test/verification:** Correct the fixtures in all four test files to the **real** `{"type":"assistant_text","payload":"{\"text\":\"...\"}"}` wire shape (they currently pass a top-level `text` the daemon never sends). Add at least one test that **positively asserts** the agent's actual text appears in the main-card callback body — not merely that a `BRAINROT_CALLBACK` message exists.
- **Acceptance criteria (DoD):**
  - Both builders decode the two-level shape (or consume Item 3's pre-extracted text).
  - Fixtures use the real wire shape; a test positively asserts the agent's text in the callback body.
  - A sub-card run with real `assistant_text` produces a done-status callback containing that text and never the `（该 run 无文字结论）` fallback. Gate green (integration run required).

---

### Item 5 — Make `FinishRun` conditional to close the cancel/complete race (CB-3) [medium]

- **Spec ID:** CB-3 (`run-complete-toctou-cancel-overwrite`)
- **Files touched:** `pkg/db/queries/queue.sql:31-34` (`FinishRun`) → regen `pkg/db/generated/queue.sql.go`; `internal/service/run.go:68-116` (`Complete`)
- **Concrete change:** Add `AND status NOT IN ('done','failed','canceled')` to `FinishRun`'s `WHERE` clause so the write no-ops when the row is already terminal (the `COALESCE` on `session_id` is unaffected). Change `FinishRun` to report rows affected (`:execrows`, or `:one ... RETURNING`). In `Run.Complete`, **bail when zero rows were updated** — so `promoteQueued`, the `RunCompleted` event, and the `auto_callback`/`triggerCrossCardCallback` do **not** fire on a no-op completion. The in-Go terminal guard at `run.go:83-85` becomes a fast-path, not the sole defense.
- **Test/verification:** Integration test: a run set to `canceled` is **not** overwritten by a subsequent `Complete(..., "done")`, and no `RunCompleted`/callback side effects fire for that no-op (assert no callback message posted, no promote).
- **Acceptance criteria (DoD):**
  - `FinishRun` is conditional and reports rows affected; `Complete` bails on zero rows before any side effect.
  - Test proves the cancel survives a late `done`, with no spurious events/callback. Gate green (integration run required).

---

### Item 6 — Distinguish status codes + add a handler test for the manual-callback endpoint (CB-6) [medium]

- **Spec ID:** CB-6 (`no-handler-test-for-callback-endpoint`)
- **Files touched:** `internal/handler/task.go:104-116` (`Callback`); new handler test (integration-tagged) in `internal/handler/`
- **Concrete change:** In the `Callback` handler, stop blanket-mapping every service error to 400. Add `errors.Is(err, service.ErrForbidden) → http.StatusForbidden` (mirroring `agent.go`/`artifact.go`); success returns its documented success code; malformed `task_id` returns 400. (Optional, only if time: introduce typed sentinels for "no main card"/"no terminal run" so they can map to 404/409 — but this requires changing the service's untaxed `errors.New`, so treat as a follow-up unless trivial.)
- **Test/verification:** Add an integration-tagged handler test (follow the `runs_test.go` pattern) covering: success, bad-uuid → 400, viewer caller → 403, and the no-main-card / no-terminal-run paths.
- **Acceptance criteria (DoD):**
  - `Callback` returns 403 on `ErrForbidden`, 400 on bad uuid, success code on success.
  - Handler test exists and covers the listed cases. Gate green (integration run required).

---

### Item 7 — Make the documented test gate honest for service/handler changes (TEST-1) [medium]

- **Spec ID:** TEST-1 (`short-gate-skips-all-service-logic`)
- **Files touched:** `backend/CLAUDE.md` (gate docs ~`:76`), root `D:/brainrot-workspace/CLAUDE.md` (~`:75`); optionally new `-short` unit tests in `internal/service/`
- **Concrete change:** Pick option (a) or (b) from the spec. **(a)** Update both `CLAUDE.md` files so the documented pre-commit gate is `go test -short ./... && go test -tags=integration ./...` whenever Docker is up, and state integration tests are **required** (not optional) before committing service/handler diffs. **(b)** Additionally/alternatively add pure-unit (`-short`, no DB) tests for the highest-risk branches via injectable interfaces: at minimum `Run.Complete` status validation, the depth-cap in `triggerCrossCardCallback`, and `promoteQueued`'s target-selection loop. Prefer doing (a) (low risk, immediate) and as much of (b) as the existing seams allow.
- **Test/verification:** If (b): the new `-short` tests run and pass under `go test -short ./internal/service/...`. If (a)-only: docs change, verify wording no longer implies `-short` alone suffices.
- **Acceptance criteria (DoD):**
  - Neither `CLAUDE.md` implies `-short` alone is a sufficient gate for service/handler changes.
  - Any added unit tests pass under `-short`. Gate green.

---

### Item 8 — Resolve the dead callback depth ceiling (CB-4) [low]

- **Spec ID:** CB-4 (`callback-depth-ceiling-dead`, merges `dead-depth-loop-guard`, `callback-depth-cap-is-dead-code`)
- **Files touched:** `internal/service/callback.go:81,88-91,127`; `internal/service/run.go:113`; `internal/service/task.go:258`
- **Concrete change:** Pick **(a)** keep-the-seed-and-label (lowest risk, matches the spec's documented intent): add an inline comment at `callback.go:89` (and note `run.go:113` and `task.go:258`) stating the guard is currently unreachable — `depth` never exceeds 1 — and only becomes live once a Jeff-dispatch re-entrant path parses the inbound `callback_depth` header back in, cross-referencing the design spec. (Option (b) "make it real" or (c) "delete it" are heavier and only if the team decides the second hop is/ isn't on the roadmap — default to (a).)
- **Test/verification:** If (a): no behavior change, gate green is sufficient (no new test). If (b): add a test driving depth to 4 asserting no callback message is posted.
- **Acceptance criteria (DoD):** No future reader can mistake the inert counter for active loop protection. Gate green.

---

### Item 9 — Correct the misleading "callbacks visible when run finishes" comment (CB-5) [low]

- **Spec ID:** CB-5 (`missed-jeff-wake-on-concurrent-callbacks`)
- **Files touched:** `internal/service/callback.go:144-147` and its mirror in `internal/service/task.go`
- **Concrete change:** Fix the comment to state that a dropped (ON CONFLICT) callback is consumed only when Jeff is **next re-enqueued by some other trigger**, not automatically at the current run's completion. (The larger "re-wake on completion" fix is an explicit follow-up that conflicts with the §10.2 decision to keep `promoteQueued` ignorant of system messages — do **not** implement it here.)
- **Test/verification:** Comment-only; gate green is sufficient.
- **Acceptance criteria (DoD):** Comment accurately describes the dedupe/liveness behavior. Gate green.

---

### Item 10 — Re-validate snapshot `CustomEnv`/`CustomArgs` in the claude backend (SEC-4) [low]

- **Spec ID:** SEC-4 (`daemon-trusts-snapshot-env-args-no-revalidation`)
- **Files touched:** `internal/daemon/backend/claude/claude.go:102,190` (and shared validation helpers); complementary `internal/service/project_marketplace.go:748-765`
- **Concrete change:** Mirror the server-side allowlist (`validateAgentEnv`/`validateAgentArgs`: prefix allowlist `ANTHROPIC_*`/`MCP_*`/`CLAUDE_*`, banned keys PATH/HOME/LD_PRELOAD/…, dangerArgs `--dangerously-skip-permissions`) in the claude backend **before** building `cmd.Env`/`args`; reject the run on violation — matching the name-regex defense-in-depth already at `claude.go:451-457`. Complementary: have `ForkTemplate` re-validate cloned agent env/args before `qtx.CreateAgent` so an unvalidated row never persists.
- **Test/verification:** A test proves a snapshot carrying a banned env key or `--dangerously-skip-permissions` in `CustomArgs` makes the daemon **refuse** the run rather than spawn claude with it.
- **Acceptance criteria (DoD):** Backend refuses runs with disallowed env/args; fork path re-validates. Gate green.

---

### Item 11 — Validate the agent `Model` field (IMP-2) [low]

- **Spec ID:** IMP-2 (`agent-model-not-validated-arg-injection-surface`)
- **Files touched:** `internal/service/agent_validate.go` (new `validateModel`); `internal/service/agent.go:360` (Create), `:472` (Update)
- **Concrete change:** Add `validateModel` allowing only a conservative charset (e.g. `^[A-Za-z0-9._:-]{1,64}$`), **explicitly rejecting a leading `-`** (require first char alphanumeric), while allowing empty string (so `textOrNull` stores NULL and the daemon's `if task.Model != ""` guard applies). Call it in both `Agent.Create` and `Agent.Update` alongside the other validators.
- **Test/verification:** Unit test (`-short`, pure function — `agent_validate_test.go` is already short-tagged): valid models pass, leading-`-` rejected, over-length rejected, empty allowed.
- **Acceptance criteria (DoD):** `validateModel` exists, is wired into Create+Update, and rejects leading-`-`/invalid charset while allowing empty. Unit test passes under `-short`. Gate green.

---

### Item 12 — Add observability to `triggerCrossCardCallback`'s silent error paths (IMP-4) [low]

- **Spec ID:** IMP-4 (`callback-silent-error-swallowing-no-observability`)
- **Files touched:** `internal/service/callback.go:88-171` (add `log` import)
- **Concrete change:** Add warn/debug `log.Printf` lines (mirroring `sweeper.go`'s style) on at least: (1) `InsertSystemMessage` failure (`:138-140`), (2) `EnqueueTask` failure / `GetAgent`-or-unbound branch (`:149-160`); optionally (3) the `GetMainCardByProject` legacy-project branch (`:99-102`). The function still returns `nil` / never fails run completion — it just no longer returns silently.
- **Test/verification:** Logging-only; gate green is sufficient (no new test required, though the existing integration callback tests must still pass).
- **Acceptance criteria (DoD):** The named error paths log before returning; control flow unchanged (still never fails completion). Gate green.

---

### Item 13 — Co-locate authz with `Runtime.Revoke` (or delete it) (SEC-5) [low]

- **Spec ID:** SEC-5 (`runtime-revoke-ignores-caller-latent`)
- **Files touched:** `internal/service/runtime.go:219-222`; if keeping, `pkg/db/queries/runtimes.sql:45` → regen
- **Concrete change:** Pick **(a)** delete `Runtime.Revoke` until a route needs it (lowest risk — it is dead code with only a unit-test caller); OR **(b)** embed `s.ws.requireRole(ctx, wsID, caller, RoleOwner)` **and** verify the runtime's `workspace_id == wsID` (or add `WHERE workspace_id = $2` to `RevokeRuntime`) inside the method. Either way, the method must no longer accept `caller`/`wsID` params it silently ignores.
- **Test/verification:** If (b): unit/integration test that a non-owner caller is rejected and a runtime in a different workspace cannot be revoked. If (a): update/remove the existing unit test (`runtime_test.go`) that calls it.
- **Acceptance criteria (DoD):** No method silently ignores authz params; if kept, it enforces owner role + workspace scoping. Gate green.

---

### Item 14 — Test `runner.go handleTask` status discrimination (TEST-2) [low]

- **Spec ID:** TEST-2 (`runner-handletask-status-discrimination-untested`)
- **Files touched:** `internal/daemon/runner_test.go` (extend); uses `internal/daemon/backend/fake`
- **Concrete change:** Add a test that injects the existing `fake` backend into a `Daemon` (via `BackendFactory` and `newTestDaemon(t)`) and an `httptest`-backed `Client`, then drives `handleTask` to assert status outcomes: (a) backend returns nil → `Complete` called with `status=done`; (b) backend returns an error with a live ctx → `status=failed` + `errStr` set; (c) canceled ctx → `status=canceled`. Since `d.Client` is a concrete `*Client`, use `httptest.NewServer` recording request bodies. Lock-release-before-Complete ordering may be asserted indirectly (e.g. the Complete handler observing the lock file already gone) — status outcomes are the primary assertions.
- **Test/verification:** `go test -run TestHandleTask ./internal/daemon/...` (this is a daemon test; check whether it needs the `integration`/`claude_cli` tags — the `fake` backend should keep it `-short`-runnable).
- **Acceptance criteria (DoD):** Test asserts the three status outcomes; passes. Gate green.

---

### Item 15 — Pin the tautological manual-callback assertion (TEST-3) [low]

- **Spec ID:** TEST-3 (`manual-callback-test-tautological-assertion`)
- **Files touched:** `internal/service/task_callback_test.go:48-60`
- **Concrete change:** Change line 60 from `require.GreaterOrEqual(t, count, 1)` to `require.Equal(t, 2, count)` (auto + manual), OR remove the sub-card's `auto_callback` flag so the manual path is isolated and assert exactly 1. A no-op `FireManualCallback` must fail this test.
- **Test/verification:** `go test -tags=integration -run TestTask_SetAutoCallbackAndManualCallback ./internal/service/`.
- **Acceptance criteria (DoD):** The assertion is exact; a no-op manual callback would fail it. Gate green (integration run required).

---

### Item 16 — Cover `buildCallbackContent` empty-input fallbacks; resolve DeepLink dead branch (TEST-4) [low]

- **Spec ID:** TEST-4 (`callback-empty-text-fallback-branches-untested`)
- **Files touched:** `internal/service/callback_test.go:10-69` (pure-function, `-short`); possibly `internal/service/callback.go`/`task.go` if wiring DeepLink
- **Concrete change:** Add table cases for: done + empty `LastText` (→ `（该 run 无文字结论）`), failed + empty `ErrText` (→ `（无错误详情）`), and canceled + empty `LastText` (preamble only). For `DeepLink`: either wire it through both real callers (`callback.go:123-131`, `task.go:254-262`) as a genuine link-to-child-card affordance, or **delete** the field + branch so the test stops covering dead production code. Prefer deletion unless the link is desired.
- **Test/verification:** `go test -short -run TestBuildCallbackContent ./internal/service/` — pure function, runs under `-short`.
- **Acceptance criteria (DoD):** Three empty-input branches have table cases; DeepLink is either wired or removed (no phantom coverage). Gate green.

---

### Item 17 — Consolidate the duplicated cross-card callback flow (IMP-1) [low]

- **Spec ID:** IMP-1 (`manual-callback-logic-duplicated`, merges `wake-jeff-duplication`, `callback-wake-jeff-duplicated-untested-divergence`, `callback-on-run-receiver-misplaced`)
- **Files touched:** `internal/service/callback.go:88-171`, `internal/service/task.go:213-291`
- **Depends on:** Items 4 (CB-1) and 12 (IMP-4) should land **first** so the wire-shape/logging fixes are applied to both copies before consolidation — otherwise you'd refactor, then still have to touch both. (Alternatively, do this refactor and the CB-1/IMP-4 fixes land once in the extracted helper — but that couples items; keep them separate and sequence IMP-1 last.) Run as the **final** callback-subsystem item so all prior callback fixes are absorbed into one home.
- **Concrete change:** Extract the byte-identical wake-Jeff block into a single package-level free function `wakeManagerAgent(ctx, q, workspaceID, main, triggerMsgID)` (the only per-site difference is `workspaceID`: `run.WorkspaceID` vs `p.WorkspaceID`). Optionally a broader `postCrossCardCallback(...)` folding in `InsertSystemMessage` + `bus.Publish`. Both `triggerCrossCardCallback` and `FireManualCallback` delegate to it; the manual path's RBAC + main-card guards and the depth difference (`depth+1` vs `1`, which lives in the `buildCallbackContent` call, not the wake block — intentional) stay at the caller.
- **Test/verification:** A single test covers the extracted helper. Existing callback/jeff-wake integration tests must still pass (no behavior change). `go test -tags=integration ./internal/service/...`.
- **Acceptance criteria (DoD):**
  - The cross-card callback flow has one home (shared free function or small `Callback` service); neither `*Run` nor `*Task` owns the other's logic.
  - The wake-Jeff block exists once; a single test covers it; all existing callback tests still pass. Gate green (integration run required).

---

### Item 18 — Treat callback body as untrusted data when waking Jeff (IMP-3) [low]

- **Spec ID:** IMP-3 (`cross-card-callback-prompt-injection-into-jeff`)
- **Files touched:** `internal/service/callback.go:32-79` (`buildCallbackContent`); optionally `internal/assets/agents/jeff/CLAUDE.md` §1.5
- **Concrete change:** Fence/quote the child-card `LastText` (and `ErrText`) as untrusted **data** when splining into the callback body (e.g. wrap in a clearly-delimited fenced block), and/or update Jeff's `CLAUDE.md` §1.5 to treat everything below line 1 as quoted data rather than instructions. Do **not** touch the `bypassPermissions` default (out of scope — a deliberate product decision, not a bug fix). The spoofed-second-header concern is already mitigated (Jeff greps line 1 only).
- **Test/verification:** Extend `callback_test.go` (pure `-short`) to assert the fenced/delimited framing appears around `LastText` in the generated body.
- **Acceptance criteria (DoD):** `LastText`/`ErrText` are fenced as data in the callback body (and/or Jeff's prompt updated). Unit test asserts the framing. Gate green.

---

### Item 19 — Harden the session cookie / document TLS requirement (SEC-3) [low]

- **Spec ID:** SEC-3 (`session-cookie-insecure-plaintext`)
- **Files touched:** `internal/handler/auth.go:50-58` (Login `SetCookie`); `cmd/server/main.go:99-105`; possibly config; docs
- **Concrete change:** Drive `Secure` from config, defaulting to `true` for any non-loopback deployment. Terminate TLS in front of the server (reverse proxy or `ListenAndServeTLS`) **OR** document explicitly that the server MUST sit behind HTTPS and run with `Secure=true` there. (Optional: shorter session TTL or rotating refresh.)
- **Test/verification:** If config-driven `Secure`: a test asserts the cookie's `Secure` flag follows config. If docs-only: verify the doc states the HTTPS/`Secure=true` requirement.
- **Acceptance criteria (DoD):** `Secure` is config-driven (default true non-loopback) and/or the HTTPS requirement is documented. Gate green.

---

### Item 20 — Reconcile the untracked plan doc with shipped reality (DOC-1) [low]

- **Spec ID:** DOC-1 (`plan-doc-stale-vs-reality`)
- **Files touched:** `docs/superpowers/plans/2026-05-31-jeff-cross-card-callback.md`
- **Concrete change:** Before committing the doc, update it to reflect shipped reality (mark Task 8 Step 4 / the coverage summary as **done**; add a task for the Opus 4.7 model pin), OR move it to a status/retro doc. Do not commit a forward-looking plan that contradicts the code it ships alongside.
- **Test/verification:** Docs-only; gate green is trivially satisfied. Verify the doc no longer lists the shipped Jeff-wake as deferred.
- **Acceptance criteria (DoD):** The plan doc matches shipped+committed reality (or is relocated). No contradiction between the committed plan and `callback.go:142-161`.

---

### Item 21 — Verify the WIP model-pin under the integration tag (WIP-1) [low]

- **Spec ID:** WIP-1 (`wip-model-pin-untested-by-gate`)
- **Files touched:** none (verification + commit-message note); impl already at `internal/service/project.go:63-66`, assertion at `internal/service/project_callback_test.go:41-43`
- **Concrete change:** Before committing the WIP model-pin, **run** `go test -tags=integration -run TestProjectCreate_ProvisionsMainCardAndJeff ./internal/service/` against the Docker DB and confirm it passes. Note in the commit body that verification required the integration tag (since `-short` cannot prove it).
- **Test/verification:** The named integration test passes.
- **Acceptance criteria (DoD):** Integration test run and recorded as passing; commit message notes the integration-tag verification. Gate green.

---

## Sequencing

**Hard ordering (must be sequential):**

- **Item 3 (CB-2) before Item 4 (CB-1).** Both must land for the callback feature to actually carry text. Do the query fix first so it returns an `assistant_text` row; then make the Go decode consistent with whatever shape the query returns. They are listed as two commits so each is independently testable, but Item 4's decode must match Item 3's return shape.
- **Item 5 (CB-3) involves the same `queue.sql`/`queue.sql.go`** as Item 1's new query. Item 1 *adds* a query; Item 5 *modifies* `FinishRun`. No logical conflict, but if done close together regenerate sqlc once after the second edit and re-run the gate. Prefer Item 1 first (higher severity).
- **Item 17 (IMP-1) last among the callback-subsystem items.** It consolidates the two callback copies into one home, so all earlier callback fixes (Items 3, 4, 5, 8, 9, 12, 18) should already be applied to both copies before the refactor absorbs them. Running IMP-1 earlier would force re-touching both copies in subsequent fixes.

**Safe in any order (independent, no shared files/state):**

- **Item 2 (SEC-2)** — WS upgraders, isolated to `browser_ws.go`/`daemon_ws.go`.
- **Item 6 (CB-6)** — handler error mapping + test, isolated to `handler/task.go`.
- **Item 7 (TEST-1)** — docs (+ optional unit tests), isolated to `CLAUDE.md` files.
- **Item 10 (SEC-4)** — daemon claude backend, isolated to `claude.go` (+ `project_marketplace.go`).
- **Item 11 (IMP-2)** — `validateModel`, isolated to `agent_validate.go`/`agent.go`.
- **Item 13 (SEC-5)** — `runtime.go` (+ optional `runtimes.sql`).
- **Item 14 (TEST-2)** — daemon `runner_test.go`, test-only.
- **Item 15 (TEST-3)** — single test file `task_callback_test.go`.
- **Item 16 (TEST-4)** — `callback_test.go` (+ optional DeepLink wiring).
- **Item 19 (SEC-3)** — `auth.go`/`main.go`/docs.
- **Item 20 (DOC-1)** and **Item 21 (WIP-1)** — docs/verification, no code coupling (do these around the WIP commit).

**Note on shared files:** Items 4, 8, 9, 12, 17, 18 all touch `internal/service/callback.go` (and several touch `task.go`). They are logically independent but will produce textual merge friction if done in parallel — execute them sequentially in the listed order to keep each commit clean and the gate green between them.

**Recommended overall execution order:** the numbered order above (1 → 21). It front-loads the two high-severity items (SEC-1, then the CB-2→CB-1 pair after SEC-2/TEST-1/CB-3/CB-6), batches the low-severity callback cleanups, and ends with the consolidation refactor (IMP-1) and the docs/WIP items.
