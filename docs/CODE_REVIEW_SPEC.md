# Code Review SPEC — `github.com/zhangtema/brainrot` backend

> Authoritative, implementer-ready spec for the issues and improvements found during a full code review of `D:/brainrot-workspace/backend` (Go 1.25.3). Every entry below was adversarially verified against the real code. Each entry is self-contained: location, what's wrong, why it matters, and concrete acceptance criteria for the fixed end state.

## Overview

**Repo state at review time.** Single Go module, two long-lived binaries (server + daemon) plus two operator CLIs, sharing one `internal/` + `pkg/` tree. Postgres 17 via sqlc/pgx. The build gate is currently green: `go vet ./...`, `go build ./...`, and `go test -short ./...` all pass (no `-race`; no gcc on this machine). The server does **not** auto-migrate; latest migration is `000018_task_card_callback`.

**Uncommitted WIP was included in this review.** The working tree carries the tail end of the **Jeff cross-card callback** feature (most of which is already committed): `internal/service/project.go` pins the auto-provisioned per-project Jeff agent's model to `claude-opus-4-7`, `internal/service/project_callback_test.go` adds two matching asserts (integration-tagged), and an untracked plan doc `docs/superpowers/plans/2026-05-31-jeff-cross-card-callback.md`. The WIP is self-consistent and the green bar holds with it applied, but `-short` does not exercise it (see TEST-1 / WIP-1 / DOC-1).

**Scope.** REST + WebSocket server (`cmd/server`, `internal/handler`, `internal/service`, `pkg/db`), the daemon runtime (`internal/daemon`, `internal/daemon/backend/claude`), the in-memory pubsub + WS hubs, and the wire/protocol layer. The review's center of gravity is the **cross-card callback subsystem** (`internal/service/callback.go`, `run.go`, `task.go`, `messages.sql`) plus two cross-cutting security findings on the daemon authz boundary and the browser WebSocket upgrader. Many findings cluster around the freshly-shipped callback feature; several are duplicate observations of the same root cause and have been merged here.

**How to read severities.** `critical → high → medium → low`. "Issue" = a defect or gap with a wrong/risky current state. "Improvement" = the code works but should be restructured/hardened. Where multiple raw findings described the same defect, they are merged into one entry and the merged IDs are listed.

---

## Issues

### SEC-1 — Daemon run-scoped write endpoints accept any `run_id` without verifying ownership (IDOR / privilege escalation)
- **Severity:** high
- **ID:** `daemon-run-write-endpoints-missing-ownership-authz`
- **Location:** `internal/handler/daemon.go:96-194`; `internal/service/run.go:34-116`; `internal/service/artifact.go:33-74`; `internal/service/approval.go:48-138`; route group at `cmd/server/router.go:214-221`
- **What's wrong:** The four daemon write endpoints — `POST /api/daemon/runs/{run_id}/messages` (Messages), `/complete` (Complete), `/artifacts` (UploadArtifact), `/approvals` (RequestApproval) — are gated only by `middleware.RequireRuntime`, which authenticates that the caller is *some* valid runtime but never binds `{run_id}` to the authenticated runtime. The handlers parse `run_id` straight from the URL; the service methods (`Run.AppendAgentMessage`, `Run.Complete`, `Artifact.UploadFromDaemon`, `Approval.Request`) all do `s.q.GetRun(ctx, runID)` (`SELECT * FROM agent_task_queue WHERE id = $1`, no runtime/workspace predicate — `pkg/db/queries/queue.sql:53-54`) and mutate whatever row returns. There is no `run.RuntimeID == rt.ID` nor even `run.WorkspaceID == rt.WorkspaceID` check. `RuntimeFromCtx` is read only by `Heartbeat` and `Claim` (`daemon.go:61,79`), never by these four. The daemon **read** paths prove the team knows the pattern and the write paths skip it: `Artifact.GetForDaemon` (`artifact.go:104-118`), `Asset.GetForDaemon` (`asset.go:158-169`), and `GetPluginVersionBlobForRuntime` (`plugin.go:289-298`) all enforce `proj.WorkspaceID == runtimeWorkspaceID`.
- **Why it matters:** `IssueInstallToken` explicitly allows owner/editor/**viewer** to register a daemon and obtain valid runtime credentials (`runtime.go:63-71`). A read-only **viewer** can therefore forge agent messages, mark runs done/failed, upload artifacts, and create approval requests on any run in their workspace (`run_id`s are enumerable via `GET /tasks/{id}/runs` and WS events) — escalating past viewer. A daemon in workspace B that learns a `run_id` from workspace A can do the same cross-tenant. Blast radius is amplified by the new callback path: a forged `Complete` on a `normal` `auto_callback` card triggers `triggerCrossCardCallback` (`run.go:112-114`), injecting a system message into the victim's main card and enqueuing a Jeff run scoped to the *victim's* workspace (`callback.go:134-160`). Two guards narrow but do not close exploitation: `Run.Complete` is a no-op on already-terminal runs (`run.go:83-85`) and `Approval.Request` rejects when one is pending (`approval.go:77-78`); Messages and UploadArtifact are unconditionally exploitable against any in-flight run.
- **Acceptance criteria:**
  - A new sqlc query (e.g. `GetRunForRuntime(run_id, runtime_id)` mirroring `GetPluginVersionForRuntime`) returns `ErrNoRows` when the run does not belong to the calling runtime, OR each of the four service methods reads `middleware.RuntimeFromCtx(ctx)` and rejects when the run is not owned by that runtime.
  - Ownership is enforced in all four paths: Messages, Complete, UploadArtifact, RequestApproval. The tightest check is `run.RuntimeID == rt.ID` (each run is enqueued against a specific `RuntimeID`); at minimum `run.WorkspaceID == rt.WorkspaceID`.
  - On mismatch the endpoint returns 403 or 404 (404 preferred to avoid run-id oracle) and performs **no** mutation — no message inserted, no status change, no artifact stored, no approval row, and consequently no `triggerCrossCardCallback` side effect.
  - Integration tests prove: (a) a runtime from workspace B calling any of the four endpoints for a workspace-A run is rejected with no DB mutation; (b) a viewer-registered runtime cannot forge a message/complete/artifact/approval on a run it does not own.

### SEC-2 — Browser WebSocket upgrader accepts all origins (CSWSH exposure)
- **Severity:** medium
- **ID:** `browser-ws-checkorigin-true-cswsh`
- **Location:** `internal/handler/browser_ws.go:12-14` (package-level `upgrader`, also used by `daemon_ws.go:34`); `/ws` route at `cmd/server/router.go:205-207`; cookie at `internal/handler/auth.go:57`
- **What's wrong:** The shared gorilla upgrader sets `CheckOrigin: func(r *http.Request) bool { return true }`, so the server does no Origin validation on the browser WS handshake at `/ws`. `/ws` is authenticated purely by the `brainrot_session` cookie (`RequireSession`). A WS handshake is a credentialed GET, so an attacker page's `new WebSocket('ws://<server>:8080/ws')` would carry the victim's session cookie and the server would accept it, letting the attacker subscribe to the victim's event scopes (`browser_ws.go:34` auto-subscribes to `ScopeUser`) and read live workspace/project/task events — classic Cross-Site WebSocket Hijacking.
- **Why it matters:** The only thing blocking the drive-by today is `SameSite=Lax` (`auth.go:57`): browsers do not attach Lax cookies to script-initiated cross-site WS handshakes. That is a single, fragile control. The documented desktop/proxy topology (a `:3001` proxy that exists specifically so Lax cookies travel with the WS handshake) makes a future move to `SameSite=None` concrete, not hypothetical; a same-site subdomain XSS would also re-open it. The daemon WS path uses header auth (`daemon_ws.go:20-33`) and is unaffected, but it shares the same permissive upgrader struct, conflating two trust models.
- **Acceptance criteria:**
  - The browser hub uses its own `websocket.Upgrader` whose `CheckOrigin` validates `r.Header.Get("Origin")` against a configured allowlist of frontend/proxy origins (dev `:3000`/`:3001`/`:3011` plus the prod origin); a handshake with a missing or non-allowlisted Origin is rejected (upgrade refused).
  - The daemon WS hub uses a **separate** upgrader struct (it may keep a permissive `CheckOrigin` since it authenticates via headers, not cookies); the two upgraders are no longer the same shared `var`.
  - A test/asserted behavior demonstrates a handshake to `/ws` with a foreign `Origin` header is rejected, and a handshake with an allowlisted `Origin` succeeds.
  - CSWSH protection no longer depends solely on `SameSite=Lax`.

### TEST-1 — `go test -short ./...` gate exercises zero service/handler business logic
- **Severity:** medium
- **ID:** `short-gate-skips-all-service-logic`
- **Location:** `internal/service/*_test.go` (24 of 29 files build-tagged `//go:build integration`); `internal/handler/*_test.go` (17 of 18 files `integration`); gate docs at `backend/CLAUDE.md:76`, root `CLAUDE.md:75`
- **What's wrong:** The pre-commit gate the project documents and runs is `go test -short ./...` (no Docker). Of 29 `internal/service` test files, only 5 build under `-short` (`agent_validate`, `callback`, `marketplace_helpers`, `plugin_pack`, `project_template_manifest`) — all pure-function, no DB. Every behavioral test (RBAC, run promotion, the entire callback/Jeff-wake feature, project provisioning, the WIP model-pin) is gated behind `//go:build integration`, needing Postgres on `:5433`. Handlers are the same: 17/18 are integration-only. So the green `-short` bar confirms compilation plus a handful of pure formatters — not that any endpoint or flow works.
- **Why it matters:** A regression in `Run.Complete` / `promoteQueued` / `triggerCrossCardCallback` would not be caught by the gate the project calls mandatory before commit. The confidence the green bar implies for service/handler changes is near-vacuous.
- **Acceptance criteria:**
  - Either (a) the documented gate becomes `go test -short ./... && go test -tags=integration ./...` whenever Docker is up, and both `CLAUDE.md` files state integration tests are **required** (not optional) before committing service/handler diffs; OR (b) pure-unit (`-short`, no DB) tests are added for the highest-risk branches using injectable interfaces — at minimum `Run.Complete` status validation, the depth-cap in `triggerCrossCardCallback`, and `promoteQueued`'s target-selection loop.
  - The two `CLAUDE.md` files no longer imply `-short` alone is a sufficient gate for service/handler changes.

### CB-1 — Cross-card callback never extracts the agent's last text (wrong wire shape)
- **Severity:** high
- **ID:** `callback-lasttext-wire-shape-mismatch`
- **Location:** `internal/service/callback.go:107-117` (auto path `triggerCrossCardCallback`); `internal/service/task.go:239-249` (manual path `FireManualCallback`)
- **What's wrong:** Both callback builders read the sub-card agent's final message by unmarshalling the stored content directly into `struct{ Text string `json:"text"` }` — reading a **top-level** `text` key. But the daemon stores every agent message wrapped as `{"type": ev.Type, "payload": string(ev.Payload)}` (`runner.go:112-115`), where the actual text is a **stringified JSON nested under `payload`** (for `assistant_text`, `stream.go:57-59` sets `Payload = json.Marshal({"text": ...})`, so the row is `{"type":"assistant_text","payload":"{\"text\":\"...\"}"}`). There is no top-level `text` key on any real daemon-produced message. The storage path is verbatim (`handler/daemon.go:111` → `run.go:42-51` `AppendAgentMessage` marshals content straight into the column; `wire.ToMessageView` is read-side only and not on this path).
- **Why it matters:** `lastText` is **always empty** in production, so every successful callback body falls into the `（该 run 无文字结论）` fallback (`callback.go:48-51`). The done-status callback — the feature's primary value — silently degrades to a content-free notice. The unit/integration tests mask this by passing fixtures with a top-level `text` the daemon never sends (`callback_trigger_test.go:48`, `jeff_wake_test.go:105/161/220`, `task_callback_test.go:47`), and **no test asserts the callback body text at all**, giving false-green confidence.
- **Acceptance criteria:**
  - Both `triggerCrossCardCallback` and `FireManualCallback` decode the two-level shape: read `content.payload` (a string), then `json.Unmarshal` that string into `{ Text string }`.
  - The fix is robust to `result`-terminated runs: extraction targets the last message whose `type == "assistant_text"` (coordinate with CB-2), not merely the highest-seq agent row; a `result`-terminated run yields the assistant's last text, not empty.
  - Test fixtures use the real `{type, payload-stringified-json}` wire shape, and at least one test **positively asserts** the agent's actual text appears in the main-card callback body (not just that a `BRAINROT_CALLBACK` message exists).
  - With a sub-card run that produced real `assistant_text`, the generated done-status callback body contains that text and never the `（该 run 无文字结论）` fallback.

### CB-2 — `GetLastAssistantTextForRun` picks the highest-seq agent row, not the last `assistant_text`
- **Severity:** medium
- **ID:** `lastassistanttext-no-type-filter`
- **Location:** `pkg/db/queries/messages.sql:61-65` (generated mirror `pkg/db/generated/messages.sql.go:47-52`)
- **What's wrong:** The query filters only `role='agent'` and orders by `seq DESC NULLS LAST, created_at DESC LIMIT 1`, with no predicate on message type. But the daemon reports **every** non-permission backend event as `role='agent'` (`runner.go:106-122`): `tool_use`, `tool_result`, `thinking`, `system`, and the trailing `result` line all become `role='agent'` rows. A claude turn typically ends with a `result` (default case in `stream.go:38-39`) or a `tool_result`, not `assistant_text`. So even after CB-1, this query usually returns a row whose decoded type is not `assistant_text` and has no usable text. The query name promises `AssistantText` but the SQL does not constrain it.
- **Why it matters:** The two consumers (`callback.go:107-117`, `task.go:239-249`) feed the returned content as `LastText` into the cross-card callback delivered to the manager agent (Jeff) on every sub-card run completion. Without both CB-1 and CB-2 fixed, the feature still produces empty/garbage conclusions. CB-1 alone is insufficient — this query must also be corrected.
- **Acceptance criteria:**
  - The query (and its regenerated `messages.sql.go` mirror) constrains to `content->>'type' = 'assistant_text'` and returns the last such row, e.g. extracting the nested text via `(content->>'payload')::jsonb->>'text'` (coordinating with CB-1's decode).
  - For a run whose final daemon event was a `result` or `tool_result`, the query returns the agent's last actual `assistant_text` content, not the trailing frame.
  - The generated file is regenerated by sqlc (not hand-edited) and stays in sync with the `.sql` source.

### CB-3 — `Run.Complete` check-then-act race can overwrite a user cancel with done/failed
- **Severity:** medium
- **ID:** `run-complete-toctou-cancel-overwrite`
- **Location:** `internal/service/run.go:68-116`; `pkg/db/queries/queue.sql:31-34` (`FinishRun`); concurrent writer `Task.CancelActiveRun` at `internal/service/task.go:161-192` via `CancelActiveRunForCard` (`queue.sql:36-41`)
- **What's wrong:** `Run.Complete` reads `run.Status` via a plain `GetRun` (`run.go:72`), checks the in-Go terminal guard (`run.go:83-85`), then calls `FinishRun` — `UPDATE agent_task_queue SET status=$2,... WHERE id=$1` with **no status predicate** and no surrounding transaction or row lock. A concurrent user cancel (`Task.CancelActiveRun`, its own tx, sets `status='canceled'`) that commits between the daemon's `GetRun` read and `FinishRun` write clobbers `'canceled'` back to `'done'`/`'failed'` — exactly the resurrection the `run.go:79-85` comment claims the guard prevents. The two are independent concurrent server requests sharing no lock; the guard is a fast-path optimization, not a correctness barrier.
- **Why it matters:** A user-initiated cancel can be silently undone, and the spurious `done` overwrite also fires `promoteQueued` (`run.go:107-108`) and `auto_callback` (`run.go:112`), emitting a `RunCompleted` event and a cross-card callback for a run the user canceled. (The queued-message resurrection is partly mitigated because the cancel tx also runs `ClearQueuedMessagesForCard`, but the status clobber and spurious events are not.)
- **Acceptance criteria:**
  - `FinishRun`'s `WHERE` clause includes `AND status NOT IN ('done','failed','canceled')` so the write is conditional and no-ops when the row is already terminal (the `COALESCE` on `session_id` is unaffected). Optionally also wrap `GetRun` + guard + `FinishRun` in a tx with `SELECT ... FOR UPDATE`, but the predicate alone closes the hole.
  - `FinishRun` reports rows affected (e.g. `:execrows` or `:one ... RETURNING`); `Run.Complete` bails when zero rows were updated, so `promoteQueued`, the `RunCompleted` event, and the `auto_callback` callback do **not** fire on a no-op completion.
  - A test demonstrates: a run set to `canceled` is not overwritten by a subsequent `Complete(..., "done")`, and no `RunCompleted`/callback side effects fire for that no-op.

### CB-4 — Cross-card callback depth ceiling is dead code (no loop protection)
- **Severity:** low
- **ID:** `callback-depth-ceiling-dead` (merged with `dead-depth-loop-guard`, `callback-depth-cap-is-dead-code` — three findings, same defect)
- **Location:** `internal/service/callback.go:81` (const `maxCallbackDepth`), `:88-91` (guard), `:127` (`Depth: depth+1` write); `internal/service/run.go:113` (sole caller, `depth=0`); `internal/service/task.go:258` (`FireManualCallback` hardcodes `Depth:1`)
- **What's wrong:** `triggerCrossCardCallback` is invoked from exactly one site (`run.go:113`) with a hardcoded `depth=0`, and is never called recursively. The incremented depth flows only into the message **content** (`callback.go:127`) and header string; no code path ever reads `callback_depth` back out of a message to re-seed a subsequent call. `FireManualCallback` bypasses the trigger fn entirely and hardcodes `Depth:1`. So `depth` is always 0 or 1, and `if depth > maxCallbackDepth (=3)` (`callback.go:89`) is structurally unreachable. The real loop prevention is structural: `card.Kind == "main"` early-return (`callback.go:96`) and `Complete` firing only for `card.Kind == "normal"` (`run.go:112`), plus Jeff's prompt discipline (never @-mentions sub-cards).
- **Why it matters:** The subsystem map and code comments advertise "depth-capped at 3" as a safety mechanism; it is inert. No actual loop exists today (no second hop is wired), but the only quantitative safety net against a runaway callback→Jeff→dispatch→callback chain does not function. The design spec (`2026-05-30-jeff-cross-card-callback-design.md` §306/§339/§360) documents this as an intentional, deferred follow-up — the `depth=` header is deliberately seeded for a future hop — so the defect is "premature/dead code + slightly misleading comment," not "missing protection."
- **Acceptance criteria:** one of:
  - **(a) Keep the seed, label it:** add an inline comment at `callback.go:89` (and note both `run.go:113` and `task.go:258`) stating the guard is currently unreachable — `depth` never exceeds 1 — and only becomes live once a Jeff-dispatch re-entrant path parses the inbound `callback_depth` header back in, cross-referencing the spec; OR
  - **(b) Make it real:** when Jeff re-dispatches off a callback trigger, propagate the inbound `callback_depth` (from the triggering system message's content/`BRAINROT_CALLBACK` header) into the new run so `triggerCrossCardCallback` seeds `depth` from it instead of `0`; both the auto path and the manual path (`FireManualCallback`) seed depth from inbound metadata; add a test driving depth to 4 that asserts no callback message is posted; OR
  - **(c) Delete it:** remove `maxCallbackDepth`, the `depth` parameter, and the `callback_depth`/`depth=` fields, and document `card.Kind=="main"` as the sole loop guard.
  - Whichever path is taken, no future reader can mistake an inert counter for active loop protection.

### CB-5 — Second callback while Jeff is mid-run lands a message but never re-wakes Jeff
- **Severity:** low
- **ID:** `missed-jeff-wake-on-concurrent-callbacks`
- **Location:** `internal/service/callback.go:142-161` (auto path) and `internal/service/task.go:273-282` (manual path) — comment at `callback.go:144-147`; `pkg/db/queries/messages.sql:39-45` (`NextQueuedMessage`)
- **What's wrong:** When two sub-cards finish close together, the first callback wakes Jeff via `EnqueueTask`; the second hits the partial-unique active index and is dropped by `ON CONFLICT DO NOTHING` (correct dedupe). The comment claims "the accumulated callbacks are visible when Jeff's current run finishes." But nothing re-wakes Jeff after its run completes: `Run.Complete` re-dispatches only via `promoteQueued`, which selects from `NextQueuedMessage` filtered to `role='user' AND (metadata->>'queued')::boolean = true`. Callback messages are `role='system'` and never marked queued, so they are never promoted; a main-card completion is also skipped by the `card.Kind=='normal'` auto-callback gate. So a callback that arrived while Jeff was busy sits unprocessed until some unrelated user message or new sub-card completion happens to re-enqueue Jeff.
- **Why it matters:** The "visible when current run finishes" assertion has no mechanism behind it — a strictly-last callback with no subsequent main-card activity can sit unprocessed indefinitely (a liveness gap). The callback message is durably persisted and visible in card history, and the spec (§10.2) explicitly accepts not teaching `promoteQueued` about system messages, so the worst case is delayed aggregation of one callback, not data loss.
- **Acceptance criteria:**
  - **Minimum:** the misleading comment at `callback.go:144-147` (and its mirror in `task.go`) is corrected to state that a dropped callback is consumed only when Jeff is next re-enqueued by some other trigger, not automatically at the current run's completion.
  - **Optional (larger scope, follow-up):** on Jeff's main-card run completion, check for unprocessed callback system messages newer than the run's trigger and re-enqueue Jeff (or track a "pending callbacks" flag on the main card consumed at run completion). If pursued, it must not conflict with the §10.2 decision to keep `promoteQueued` ignorant of system messages.

### CB-6 — Manual-callback HTTP endpoint has no handler test; RBAC/404 errors collapse to 400
- **Severity:** medium
- **ID:** `no-handler-test-for-callback-endpoint`
- **Location:** `internal/handler/task.go:104-116` (`Callback`); route registered at `cmd/server/router.go:148`; service `FireManualCallback` at `internal/service/task.go:213-291`
- **What's wrong:** The new `POST /tasks/{task_id}/callback` endpoint is reachable but has no handler-level test (no `*_test.go` references `th.Callback` or the route; the e2e harness at `test/e2e/harness_test.go:124-127` registers Create/List/Patch/CancelRun but omits Callback). The handler maps **every** service error to `http.StatusBadRequest` (`task.go:112`), including RBAC denials — `FireManualCallback` calls `s.ws.requireRole` (`task.go:222`) and `s.proj.Get` (`task.go:218`), both of which return the typed `service.ErrForbidden`. The established pattern elsewhere (`handler/agent.go:103-104,121-122,167-168,297-299`; `handler/artifact.go:46-49`) maps `service.ErrForbidden` to 403. Callback is the outlier; "project has no main card" / "no completed run on this card" / "cannot callback from a main card" also collapse to 400.
- **Why it matters:** A viewer/non-member caller gets 400 instead of 403, diverging from the codebase's own convention and masking authorization failures from clients. The HTTP adapter's uuid-parse path, `MustUserID`, and status mapping are entirely unverified, so these conflations can regress silently.
- **Acceptance criteria:**
  - The `Callback` handler distinguishes status codes: `errors.Is(err, service.ErrForbidden) → 403` (mirroring `agent.go`/`artifact.go`); success returns its documented success code; a malformed `task_id` returns 400.
  - (Optional refinement) "no main card" / "no terminal run" map to 404/409 rather than 400 — requires typed sentinel errors in the service first, since those are currently untyped `errors.New`.
  - A handler test (integration-tagged, following the `runs_test.go` pattern) covers at least: success, bad-uuid → 400, viewer caller → 403, and the no-main-card / no-terminal-run paths.

### SEC-3 — Session cookie set `Secure=false` and served over plaintext HTTP
- **Severity:** low
- **ID:** `session-cookie-insecure-plaintext`
- **Location:** `internal/handler/auth.go:50-58` (Login `SetCookie`); `cmd/server/main.go:99-105` (`ListenAndServe`, no TLS); TTL at `internal/service/auth.go:23`
- **What's wrong:** The login handler sets the session cookie with `HttpOnly=true` and `SameSite=Lax` (good) but `Secure=false` (hardcoded), and the server runs `ListenAndServe` (plaintext HTTP) on `:8080` with no TLS path anywhere (no `ListenAndServeTLS`/`tls.Config`/config-driven `Secure` in the tree). A 30-day session token (`sessionTTL = 30 * 24h`) travels in cleartext and is sniffable on any shared segment; `Secure=false` also lets the cookie ride a downgraded connection. (Note: the DB stores only a hash of the token via `HashSessionToken`, so the at-rest story is fine — but the wire exposure stands and the cookie value is a directly replayable bearer credential.)
- **Why it matters:** For a self-hosted loopback desktop product this is partly by-design, but the documented topology (desktop shell + dev-proxy, members on their own machines, cross-origin notes) implies non-loopback use is expected. A sniffed/replayed token grants full session access (`ValidateSession` resolves the user from it).
- **Acceptance criteria:**
  - `Secure` is driven from config and defaults to `true` for any non-loopback deployment.
  - TLS is terminated in front of the server (reverse proxy or `ListenAndServeTLS`), OR documentation explicitly states the server MUST sit behind HTTPS and run with `Secure=true` there.
  - (Optional) a shorter session TTL or rotating refresh reduces the blast radius of a sniffed token.

### SEC-4 — Daemon applies snapshot `CustomEnv`/`CustomArgs` verbatim without re-validating the allowlist
- **Severity:** low
- **ID:** `daemon-trusts-snapshot-env-args-no-revalidation`
- **Location:** `internal/daemon/backend/claude/claude.go:102` (args append), `:190` (`mergeEnv`); `internal/daemon/runner.go:87-88` (snapshot→Task); server-only allowlist `internal/service/agent_validate.go:138-183`; bypass path `internal/service/project_marketplace.go:748-765,544`
- **What's wrong:** `custom_env` is restricted to `ANTHROPIC_*`/`MCP_*`/`CLAUDE_*` with a banned-key set (PATH/HOME/LD_PRELOAD/...), and `custom_args` blocks `--dangerously-skip-permissions` — but **only** at the service layer on agent create/update. The daemon's claude backend takes `task.CustomEnv`/`task.CustomArgs` straight from the `AgentSnapshot` and feeds them to `mergeEnv` (no filtering, `claude.go:367-373`) and `args = append(args, task.CustomArgs...)` with no re-validation. The daemon *does* re-validate skill/command/subagent **names** a few lines below (`claude.go:451-457`, "the daemon must never trust a snapshot's contents"), but env/args get no such defense-in-depth. There is already an in-tree path that bypasses `validateAgentArgs`: `ProjectMarketplace.ForkTemplate` re-inserts cloned agents via `qtx.CreateAgent` directly (`project_marketplace.go:748-765`) carrying `CustomArgs` verbatim from the manifest (`:544`).
- **Why it matters:** The daemon spawns claude with `--permission-mode bypassPermissions` by default (`claude.go:88`), so a validation gap is RCE-on-host. The fork path resets `CustomEnv` to `{}` (so the env half is unreachable via fork today) and a manifest SHA-256 tamper-guard blocks post-freeze byte tampering (`:697`), so this is a real missing defense-in-depth layer with a concrete validator-bypass code path present, not a presently-exploitable RCE.
- **Acceptance criteria:**
  - The claude backend mirrors `validateAgentEnv`/`validateAgentArgs` (prefix allowlist + banned keys + dangerArgs) before building `cmd.Env`/`args`, and rejects the run on violation — matching the name-regex defense-in-depth already at `claude.go:451-457`.
  - (Complementary) `ForkTemplate` re-validates cloned agent env/args before `qtx.CreateAgent`, so an unvalidated row never persists.
  - A test proves a snapshot carrying a banned env key or `--dangerously-skip-permissions` in `CustomArgs` causes the daemon to refuse the run rather than spawn claude with it.

### SEC-5 — `Runtime.Revoke` ignores caller/wsID and relies on a handler check that doesn't exist (latent)
- **Severity:** low
- **ID:** `runtime-revoke-ignores-caller-latent`
- **Location:** `internal/service/runtime.go:219-222`; query `pkg/db/queries/runtimes.sql:45`
- **What's wrong:** `Runtime.Revoke(ctx, runtimeID, caller, wsID)` discards `caller` and `wsID` and just calls `RevokeRuntime(ctx, runtimeID)` — an `UPDATE ... WHERE id = $1` scoped only by id, no workspace predicate. The doc comment punts authz to a handler ("The handler must verify caller is workspace owner."), but no route mounts it (no runtime DELETE/revoke in the router; the only caller is the unit test). It is dead code today, but as written it is a trap: a future handler trusting the comment would revoke any runtime by id with no authorization — inconsistent with the sibling `IssueInstallToken`, which does in-service `requireRole`.
- **Why it matters:** Co-locating authz with the method prevents the trap before it gains a route. The gap is twofold: no role check AND no workspace scoping (so even a correct role check on `wsID` wouldn't stop revoking a runtime in a different workspace).
- **Acceptance criteria:** one of:
  - **(a)** Delete `Runtime.Revoke` until a route needs it; OR
  - **(b)** Embed `s.ws.requireRole(ctx, wsID, caller, RoleOwner)` **and** verify the runtime's `workspace_id == wsID` (or add `WHERE workspace_id = $2` to `RevokeRuntime`) inside the method, so it is safe regardless of caller discipline.
  - The method no longer accepts `caller`/`wsID` parameters that it silently ignores.

### TEST-2 — `runner.go handleTask` lifecycle (cancel→canceled vs error→failed, release-before-Complete) has no test
- **Severity:** low
- **ID:** `runner-handletask-status-discrimination-untested`
- **Location:** `internal/daemon/runner.go:124-160` (discrimination at `:126-132`); only existing test is `runner_test.go` (`TestToBackendHistory`, a pure helper)
- **What's wrong:** `handleTask` is the run lifecycle's riskiest hot path — `ctx.Err()→'canceled'` vs `err→'failed'+errStr` discrimination (`:126-132`), release-workdir-lock-**before**-`Complete` ordering to avoid promote collisions (`:154-158`), and dead-letter-on-report-failure (`:116-121`). The only test exercises `toBackendHistory`, a trivial slice mapper. None of the lifecycle branching is covered. The path is well-logged so it's observable in production, but the cancel-vs-fail branch is exactly the kind of subtle logic that silently regresses.
- **Why it matters:** A regression flipping cancel/fail discrimination, or reordering lock-release vs Complete, would not be caught by any test.
- **Acceptance criteria:**
  - A test injects the existing `fake` backend (`internal/daemon/backend/fake`) into a `Daemon` (via the injectable `BackendFactory` and `newTestDaemon(t)` helper) and an `httptest`-backed `Client`, then drives `handleTask` to assert: (a) backend returns nil → `Complete` called with `status=done`; (b) backend returns an error with a live ctx → `status=failed` and `errStr` set; (c) a canceled ctx → `status=canceled`.
  - Status outcomes are the primary assertions (since `d.Client` is a concrete `*Client`, use `httptest.NewServer` recording request bodies; lock-release-before-Complete ordering may be asserted indirectly, e.g. the Complete handler observing the lock file already gone).

### TEST-3 — `TestTask_SetAutoCallbackAndManualCallback` asserts `>= 1` where the subject requires `== 2`
- **Severity:** low
- **ID:** `manual-callback-test-tautological-assertion`
- **Location:** `internal/service/task_callback_test.go:48-60`
- **What's wrong:** The test fires an auto-callback (`runS.Complete` at `:48`, sub has `auto_callback=true`, `kind='normal'` by default) and then the manual callback under test (`FireManualCallback` at `:51`). The auto-callback alone produces `count==1`. The comment at `:59` correctly says the expected total is 2 (one auto + one manual), but the assertion at `:60` is `require.GreaterOrEqual(t, count, 1)`. So `FireManualCallback` — the actual subject — could be a complete no-op and the test would still pass.
- **Why it matters:** The assertion does not verify the behavior the test name claims. (The exact behavior is partially backstopped by `jeff_wake_test.go:251`'s `require.Equal(t, 2, ...)` in the SecondCallback test, which fires `FireManualCallback` twice — so the risk is mitigated, not unguarded.)
- **Acceptance criteria:**
  - `task_callback_test.go:60` asserts `require.Equal(t, 2, count)` (auto + manual), OR the sub-card's `auto_callback` flag is removed so the manual path is isolated and the test asserts exactly 1.
  - A no-op `FireManualCallback` would fail this test.

### TEST-4 — `buildCallbackContent` empty-input fallback branches are untested; DeepLink branch is dead in production but "covered"
- **Severity:** low
- **ID:** `callback-empty-text-fallback-branches-untested`
- **Location:** `internal/service/callback.go:48-69` vs `internal/service/callback_test.go:10-69`; production callers `callback.go:123-131`, `task.go:254-262`
- **What's wrong:** `buildCallbackContent` is the only callback unit in the `-short` gate. Its three happy paths are tested, but the empty-input fallbacks are not: done with `LastText==""` emits `（该 run 无文字结论）` (`:50-52`), failed with `ErrText==""` emits `（无错误详情）` (`:57-58`), and canceled with `LastText==""` emits only the preamble (`:62-64`). These are the branches most likely to fire in production (a run that finishes with no `assistant_text`, or a failed run whose `Error` column is NULL — both reachable since the callers initialize the strings to `""` and only fill them conditionally). Separately, the `DeepLink` branch (`:66-69`) is exercised only by the test (`callback_test.go:21`); neither production caller sets `DeepLink`, so the field and branch are effectively dead in production while the test gives them phantom coverage.
- **Why it matters:** The most-likely-to-fire branches have no regression guard, and a dead field carries false coverage.
- **Acceptance criteria:**
  - Table cases added for: done + empty `LastText` (→ `无文字结论`), failed + empty `ErrText` (→ `无错误详情`), and canceled + empty `LastText`.
  - `DeepLink` is either wired through both real callers (a genuine link-to-child-card affordance) or the field + branch are deleted so the test no longer covers dead code.

### DOC-1 — Untracked plan doc is behind the shipped implementation
- **Severity:** low
- **ID:** `plan-doc-stale-vs-reality`
- **Location:** `docs/superpowers/plans/2026-05-31-jeff-cross-card-callback.md` (untracked; Task 8 Step 4 at lines 914-918, coverage summary at line 1617); contradicted by `internal/service/callback.go:142-161` and `jeff_wake_test.go:72-119`
- **What's wrong:** The untracked plan doc still lists the Jeff-wake-via-`EnqueueTask` step as a deferred follow-up, but the wake is already implemented (`callback.go:142-161`) and tested (`jeff_wake_test.go`). The plan's Jeff-creation snippet (line 352) still shows `Model: pgtype.Text{}` and never mentions the WIP model-pin to `claude-opus-4-7`. The matching SPEC doc was already updated in commit `ae66ab9` to mark the wake done, so the staleness is internal to this untracked plan.
- **Why it matters:** Committing a forward-looking plan that contradicts shipped+committed code invites a future reader (or the Phase B executor) to re-do or second-guess shipped work. Docs/process smell, zero runtime impact.
- **Acceptance criteria:**
  - Before committing: the plan doc is updated to reflect shipped reality (mark Task 8 Step 4 / the coverage summary as done; add a task for the Opus 4.7 model pin), OR moved to a status/retro doc.
  - The repo does not commit a forward-looking plan that contradicts the code it ships alongside.

### WIP-1 — WIP model-pin (`claude-opus-4-7`) is only asserted by an integration test
- **Severity:** low
- **ID:** `wip-model-pin-untested-by-gate`
- **Location:** `internal/service/project.go:63-66` (impl); `internal/service/project_callback_test.go:41-43` (assertion, `//go:build integration`)
- **What's wrong:** The uncommitted change pins the auto-provisioned Jeff agent to `claude-opus-4-7`. The change is correct and convention-matching (`seed_qa.sql:119`, `docs/API.md:271`) and the assertion is well-paired. The gap is purely coverage-routing: `project_callback_test.go` is integration-tagged, so `go test -short ./...` (the gate run with WIP applied) never executes the assertion, and the pin only takes effect at daemon-wake runtime (also not covered by `-short`). So "build/vet/short all green with WIP applied" is no evidence the WIP works.
- **Why it matters:** A one-line, low-risk change, but the green bar that "validated" it proves nothing about it. Process/verification note, not a code defect.
- **Acceptance criteria:**
  - Before committing the WIP, `go test -tags=integration -run TestProjectCreate_ProvisionsMainCardAndJeff ./internal/service/` is run against the Docker DB and passes; the result is recorded (and ideally noted in the commit message that verification required the integration tag).

---

## Improvements

### IMP-1 — Consolidate the duplicated cross-card callback flow into one home
- **Severity:** low
- **ID:** `manual-callback-logic-duplicated` (merged with `wake-jeff-duplication`, `callback-wake-jeff-duplicated-untested-divergence`, `callback-on-run-receiver-misplaced` — four findings, one structural root cause)
- **Location:** `internal/service/callback.go:88-171` (`func (s *Run) triggerCrossCardCallback`, auto path) vs `internal/service/task.go:213-291` (`func (s *Task) FireManualCallback`, manual path); the byte-identical wake-Jeff block at `callback.go:149-161` and `task.go:271-283`; four hand-rolled `EnqueueTaskParams` assemblies total (`callback.go:152`, `message.go:161`, `run.go:179`, `task.go:274`)
- **What's wrong:** The cross-card callback is one cohesive concern split across two service structs. The auto path is a method on `*Run`; the manual path is a method on `*Task`. They share only `buildCallbackContent` (a free function, good) and otherwise reimplement the same flow: `GetMainCardByProject` → nil-check `ManagerAgentID` → `GetLastAssistantTextForRun` + unmarshal into `struct{ Text string }` → `buildCallbackContent` → `InsertSystemMessage` → the wake-Jeff block (`GetAgent` + `RuntimeID` nil-check + `marshalAgentSnapshot` + `EnqueueTask` with `resumeSession`) → `bus.Publish(TaskCallback)`. The wake-Jeff block is byte-identical except the `WorkspaceID` source (`run.WorkspaceID` vs `p.WorkspaceID`); `task.go:268`'s own comment says "mirror `triggerCrossCardCallback`". The two have already diverged (manual hardcodes `Depth:1`, auto computes `depth+1`). The file `callback.go` is named for the feature but defines a `*Run` method; there is no `Callback` service. No test asserts the two paths stay equivalent.
- **Why it matters:** This duplication is *why* the CB-1/CB-2 fixes must be applied twice — there is no single owner, so a fix to one site (e.g. the wire-shape decode, the last-text type filter, a new `EnqueueTask` param) can silently drift in the other. Resolving this once removes the drift risk for several issues above. (Note the depth divergence — `depth+1` vs `1` — lives in the separate `buildCallbackContent` calls and is intentional; the wake block itself has no `Depth` field.)
- **Acceptance criteria:**
  - The shared post-resolution tail is extracted into a single package-level free function taking `(q, bus)` (and `pool` if a tx is ever needed) — e.g. `wakeManagerAgent(ctx, q, workspaceID, main, triggerMsgID)` for the byte-identical block, and optionally a broader `postCrossCardCallback(...)` folding in `InsertSystemMessage` + `bus.Publish`.
  - Both `triggerCrossCardCallback` and `FireManualCallback` delegate to it; the per-site difference is only `workspaceID` (`run.WorkspaceID` vs `p.WorkspaceID`) and the entry preconditions/depth. The RBAC + main-card guards that are unique to the manual path stay at the caller.
  - The cross-card callback flow has one home (a shared free function or a small dedicated `Callback` service); neither `*Run` nor `*Task` owns the other's logic.
  - A single test covers the extracted helper; the wire-shape/last-text/depth fixes land in exactly one place.

### IMP-2 — Validate the agent `Model` field before passing it to `claude --model`
- **Severity:** low
- **ID:** `agent-model-not-validated-arg-injection-surface`
- **Location:** `internal/service/agent.go:360` (Create), `:472` (Update) — `Model: textOrNull(in.Model)`, no `validateModel`; daemon `internal/daemon/backend/claude/claude.go:47-49`
- **What's wrong:** Agent create/update store `in.Model` verbatim — every other field has a validator, but there is no `validateModel`, and the DB column is plain `TEXT` with no enum/check. The daemon passes it as `args = append(args, "--model", task.Model)`. Because it is `exec.Command` (no shell) and the value is positionally pinned as the operand after `--model`, it cannot become a separate flag or inject a command today, so this is not currently exploitable. The WIP pins Jeff to the safe constant `claude-opus-4-7`; the gap is for user-created agents.
- **Why it matters:** It is an unvalidated, attacker-controllable string reaching a security-relevant CLI in an otherwise-validated surface (the same CLI is hardened against arg injection elsewhere via `dangerArgs`/`bannedEnvKeys`). A future refactor that changes arg ordering/joining could turn it into argument injection.
- **Acceptance criteria:**
  - A `validateModel` is added and called in both `Agent.Create` and `Agent.Update`, allowing only a conservative charset (e.g. `^[A-Za-z0-9._:-]{1,64}$`) and **explicitly rejecting a leading `-`** (require the first character to be alphanumeric), while allowing empty string (so `textOrNull` stores NULL and the daemon's existing `if task.Model != ""` guard applies).
  - (Optional, stricter) an explicit allow-list of known model aliases, since `Model` is free-text with no DB constraint.

### IMP-3 — Treat callback body as untrusted data when it auto-wakes Jeff under `bypassPermissions`
- **Severity:** low
- **ID:** `cross-card-callback-prompt-injection-into-jeff`
- **Location:** `internal/service/callback.go:32-79` (`buildCallbackContent`), `:107-161`; `internal/service/task.go:235-283` (`FireManualCallback`); daemon `internal/daemon/backend/claude/claude.go:87-89` (`bypassPermissions` default); Jeff parse at `internal/assets/agents/jeff/CLAUDE.md:84-85`
- **What's wrong:** The callback splices the sub-card run's last `assistant_text` (LLM-produced, influenced by whoever drove the sub-card) verbatim — with no delimiter, escaping, or data/instruction framing — into a `role='system'` `BRAINROT_CALLBACK` body, then `EnqueueTask`s a Jeff run that executes with `--permission-mode bypassPermissions`. This is an untrusted-content → privileged-agent channel.
- **Why it matters:** A sub-card agent can emit text crafted to steer Jeff, which can write files / run tools without approval. The trust boundary is partly inherent to the multi-agent product design and the channel is not anonymous (`FireManualCallback` gates on owner/editor; the auto path only fires for the workspace's own agents), so this is a hardening item, not a defect. Note the spoofed-second-header concern is already mitigated — Jeff greps line 1 only (`head -1`) and `buildCallbackContent` always emits the genuine header as line 1.
- **Acceptance criteria:**
  - The child-card `LastText` (and `ErrText`) are fenced/quoted as untrusted **data** when splined into the callback body in `buildCallbackContent`, and/or Jeff's `CLAUDE.md` §1.5 treats everything below line 1 as quoted data rather than instructions.
  - (Out of scope as a "bug fix") not auto-running Jeff under `bypassPermissions` contradicts the documented system-wide design; if pursued at all it must be a deliberate product decision (e.g. scoping Jeff's tools or a deny-rule set), not framed here.

### IMP-4 — Add observability to `triggerCrossCardCallback`'s silent error paths
- **Severity:** low
- **ID:** `callback-silent-error-swallowing-no-observability`
- **Location:** `internal/service/callback.go:88-171` (no `log` import in the file)
- **What's wrong:** By design, `triggerCrossCardCallback` must never fail run completion, so every error path returns/discards silently: `GetTaskCard` err → return (`:92-95`), `GetMainCardByProject` err → return on the legacy-project branch (`:99-102`), `InsertSystemMessage` err → return (`:138-140`), `GetAgent`/`EnqueueTask` errors discarded (`:149-160`). The control flow is correct, but unlike `runner.go` (which logs at every step) and unlike `sweeper.go` in this same `service` package (which logs best-effort failures via `log.Printf`), this path emits nothing. A silent `InsertSystemMessage` failure means Jeff never learns a sub-card finished, with zero operator signal — it surfaces as a mysterious "Jeff didn't react" bug.
- **Why it matters:** A dropped callback is undiagnosable. The `service` package already depends on `log` extensively, so the fix is trivial and idiomatic.
- **Acceptance criteria:**
  - Warn/debug-level log lines are added (mirroring `sweeper.go`'s `log.Printf` style) on at least: (1) `InsertSystemMessage` failure (`:138-140`), (2) `EnqueueTask` failure / `GetAgent`-or-unbound branch (`:149-160`); optionally (3) the `GetMainCardByProject` legacy-project branch (`:99-102`).
  - The function still returns `nil` / never fails run completion — it just no longer returns silently.

---

## Appendix — finding ID → entry map

| Raw finding ID | Entry |
|---|---|
| `daemon-run-write-endpoints-missing-ownership-authz` | SEC-1 |
| `browser-ws-checkorigin-true-cswsh` | SEC-2 |
| `session-cookie-insecure-plaintext` | SEC-3 |
| `daemon-trusts-snapshot-env-args-no-revalidation` | SEC-4 |
| `runtime-revoke-ignores-caller-latent` | SEC-5 |
| `callback-lasttext-wire-shape-mismatch` | CB-1 |
| `lastassistanttext-no-type-filter` | CB-2 |
| `run-complete-toctou-cancel-overwrite` | CB-3 |
| `callback-depth-ceiling-dead` + `dead-depth-loop-guard` + `callback-depth-cap-is-dead-code` | CB-4 |
| `missed-jeff-wake-on-concurrent-callbacks` | CB-5 |
| `no-handler-test-for-callback-endpoint` | CB-6 |
| `short-gate-skips-all-service-logic` | TEST-1 |
| `runner-handletask-status-discrimination-untested` | TEST-2 |
| `manual-callback-test-tautological-assertion` | TEST-3 |
| `callback-empty-text-fallback-branches-untested` | TEST-4 |
| `plan-doc-stale-vs-reality` | DOC-1 |
| `wip-model-pin-untested-by-gate` | WIP-1 |
| `manual-callback-logic-duplicated` + `wake-jeff-duplication` + `callback-wake-jeff-duplicated-untested-divergence` + `callback-on-run-receiver-misplaced` | IMP-1 |
| `agent-model-not-validated-arg-injection-surface` | IMP-2 |
| `cross-card-callback-prompt-injection-into-jeff` | IMP-3 |
| `callback-silent-error-swallowing-no-observability` | IMP-4 |
