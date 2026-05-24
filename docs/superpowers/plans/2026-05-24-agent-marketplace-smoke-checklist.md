# Agent Marketplace — End-to-End Smoke Checklist

**Date:** 2026-05-24
**Branches:** `feature/marketplace` in both `backend` and `frontend` repos
**Spec/Plan:** `backend/docs/superpowers/plans/2026-05-24-agent-marketplace-plan.md`

## Automated verification (already passing)

Run from the worktree:

**Backend** (`backend/.worktrees/feature-marketplace/`):
- `go build ./...` → exit 0 (server binary builds)
- `go test -short ./...` → all pass
- `go test -tags=integration -count=1 ./...` → all pass (3 new marketplace service tests + 2 new message cross-ws tests + 3 new handler tests, 0 regressions; full suite ~330s/162s for service/handler)
- `go build -tags=e2e ./test/e2e/...` → exit 0

**Frontend** (`frontend/.worktrees/feature-marketplace/`):
- `pnpm typecheck && pnpm lint && pnpm test` → 236 tests pass
- `pnpm build` → succeeds; new routes `/marketplace` and `/marketplace/[agentId]` in production bundle

## Manual smoke (requires Docker + 2 browser windows + Electron)

Two browsers (regular + incognito) or two Electron sessions. Stack startup per root `CLAUDE.md`:

```bash
# Prep: ensure Docker Desktop running, then bring up postgres
cd backend
./scripts/db-up.sh                              # or docker compose up -d postgres

# Apply migrations to v12
cd backend/.worktrees/feature-marketplace
./scripts/migrate.sh up                          # should show 11/u then 12/u

# Build worktree daemon
go build -o daemon.exe ./cmd/daemon

# Terminal 1 — server (worktree)
cd backend/.worktrees/feature-marketplace
go run ./cmd/server

# Terminal 2 — frontend dev (worktree, use worktree path)
cd frontend/.worktrees/feature-marketplace
set NEXT_PUBLIC_WS_URL=ws://localhost:8080/ws
pnpm dev

# Terminal 3 — Electron desktop (main repo, not worktree)
cd desktop
npm start
```

### Test script — Alice publishes, Bob installs and uses

This is the core marketplace flow. Verifies cross-workspace agent invocation end-to-end.

1. **Register two accounts.**
   - Window A: register `alice@x.com`
   - Window B: register `bob@x.com`

2. **Alice creates a workspace + registers a daemon.**
   - Alice creates "Alice WS"
   - Alice opens Electron (or daemon-manager) → daemon registers for Alice WS
   - Verify in sidebar: "Connected" indicator on the workspace

3. **Alice creates an agent.**
   - In Alice WS → Agents → New
   - Handle: `code-reviewer`, name: "Code Reviewer", instructions: "You are a strict code reviewer."
   - Pick Alice's runtime, save

4. **Alice publishes to marketplace.**
   - Open `code-reviewer` detail page
   - Scroll to "Marketplace" section → click "Publish to marketplace"
   - Enter description: "Strict code review agent"
   - Click "Publish"
   - Verify: visibility shows "Public — 0 installs"

5. **Bob discovers it.**
   - Window B: sidebar → click **Marketplace**
   - Verify Alice's `@code-reviewer` card appears with "by Alice" + 0 installs
   - (If list is empty, refresh — initial fetch may need a tick)

6. **Bob installs into his workspace.**
   - Bob creates his own workspace "Bob WS" (if not done)
   - Click Alice's marketplace card → detail page
   - Click "Install to workspace" → pick "Bob WS"
   - Leave alias blank → click "Install"
   - Verify: redirects to `/w/[bobWsId]/agents`
   - In Bob's agents list, see two groups: "Own agents" (empty if Bob has none) and "Installed from marketplace" with `@code-reviewer` marked "Installed"

7. **Bob @-calls Alice's agent.**
   - Bob creates a project + task in his workspace
   - In task card, type `@code-reviewer review this code: print("hi")`
   - Send

8. **Alice's daemon claims the task.**
   - On Alice's Electron, daemon log should show: `[daemon:xxx] claim taskID=... agent=code-reviewer ws=<bob-ws-short>_<card-short>`
   - Claude CLI runs in workdir `~/.brainrot/workspaces/<alice-ws>/<bob-ws-short>_<card-short>/<agent-short>/workdir/`
   - **This is the cross-workspace flag**: the workdir lives under Alice's daemon root, but the path prefix includes Bob's workspace ID — proves the new path scheme works

9. **Bob sees the response.**
   - In Bob's task card, Alice's agent's response appears live via WS
   - Verify the message renders normally

10. **Concurrency / second task.**
    - Alice creates a task in her own workspace, @-calls `code-reviewer`
    - Verify it runs separately, separate workdir `<alice-ws-short>_<alice-card-short>/...`
    - Both tasks complete independently

### Edge cases

11. **Handle conflict on install.**
    - Bob creates his own agent in Bob WS with handle `code-reviewer`
    - Try to install Alice's `code-reviewer` again (or a new version) — expect 409 "handle conflict"
    - Set alias `alice-reviewer` → succeeds

12. **Unpublish.**
    - Alice unpublishes `code-reviewer`
    - Bob's `/marketplace` no longer shows it
    - Bob's existing install in Bob WS still works (he can still @-call)

13. **Uninstall.**
    - Bob's agents page → "Installed from marketplace" → click "Uninstall" on the row
    - Confirm
    - Bob @-mentions `@code-reviewer` again → mention fails (agent not in available list)

14. **Self-discovery (search).**
    - Alice in marketplace, search `code` — finds her own agent
    - Alice doesn't see "Install" if she's already in the workspace where it lives (this isn't strictly enforced; she'd just hit "already_installed" 409 if she tried)

### Owner-only enforcement

15. **Bob tries to publish Alice's agent.**
    - Bob navigates to Alice's agent detail page (if she's a member of his workspace, otherwise impossible)
    - The Publish toggle shouldn't appear because `is_installed = true` or because `runtime.user_id != bob`
    - If the toggle is somehow visible, clicking returns 403 "Only the agent owner can publish"

## Known limitations (per plan)

- **No quota / rate-limit** — marketplace agents can be overcalled, draining publisher's Claude OAuth quota
- **No per-installer blocking** — publishers can only unpublish (affects all installs), can't block specific users
- **Alias handle uniqueness via service layer, not DB constraint** — concurrent install with same alias has a tiny TOCTOU race
- **Self-install allowed** — publisher can install their own agent into their own workspace under an alias (creates second `@alias` for the same backing agent); doesn't break anything but slightly odd UX

## Rollback

```bash
cd backend/.worktrees/feature-marketplace
./scripts/migrate.sh down 1      # drops marketplace tables (12 → 11)
./scripts/migrate.sh down 1      # drops 011 plugin columns (11 → 10)
```
Frontend rollback: revert the merge commit; old `Agent.List` shape is a strict subset of `AgentRefView`, so UI degrades gracefully without `is_installed`/`effective_handle` info (own-agents-only view).
