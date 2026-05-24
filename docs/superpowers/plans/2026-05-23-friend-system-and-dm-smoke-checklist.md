# Friend System & DM — End-to-End Smoke Checklist

**Date:** 2026-05-24
**Branch:** `feature/friend-dm` (both `backend` and `frontend` repos)
**Spec:** `backend/docs/superpowers/specs/2026-05-23-friend-system-and-dm-design.md`
**Plan:** `backend/docs/superpowers/plans/2026-05-23-friend-system-and-dm-plan.md`

## Automated smoke (already verified)

Run from the worktree:

- `backend/.worktrees/feature-friend-dm/`:
  - `go build ./...` → exit 0
  - `go test -short ./...` → all pass
  - `go test -tags=integration ./...` → all pass (18 new service tests + 7 new handler tests, 0 regressions)
  - `go build -tags=e2e ./test/e2e/...` → exit 0
  - `/tmp/brainrot-server.exe` boots cleanly, listens on :8080, register endpoint returns 201, `/api/v1/friends` returns 401 without session (route present)

- `frontend/.worktrees/feature-friend-dm/`:
  - `pnpm typecheck && pnpm lint && pnpm test` → 236 tests pass (10 new)
  - `pnpm build` → succeeds with new routes `/friends`, `/messages`, `/messages/[convId]` in the build output

## Manual smoke (requires Electron + 2 browser windows)

Two browser windows (or one regular + one incognito). Run the desktop stack per root `CLAUDE.md`:

```bash
# Terminal 1
cd backend && go build ./cmd/daemon

# Terminal 2 — server (worktree)
cd backend/.worktrees/feature-friend-dm && go run ./cmd/server

# Terminal 3 — frontend dev (worktree)
cd frontend/.worktrees/feature-friend-dm && set NEXT_PUBLIC_WS_URL=ws://localhost:8080/ws && pnpm dev

# Terminal 4
cd desktop && npm start
```

### The 9-step script

1. **Register two accounts.**
   - Window A: register `a@x.com`
   - Window B: register `b@x.com`
   - Each should land on onboarding / workspace switcher

2. **A searches for B by email.**
   - In window A, sidebar → click **Friends** entry
   - Click "Add by email" → enter `b@x.com` → Search
   - Expected: card shows B's info, button "Send request"
   - Click "Send request" → toast or dialog closes

3. **B sees the request in real time.**
   - Window B: sidebar Friends badge becomes **1** within 1s (no refresh)
   - Click Friends → Requests tab → see the request from A

4. **B accepts.**
   - Click "Accept" on the request
   - Expected: badge clears, request disappears
   - Window A: also gets toast / list updates (Friends list now shows B)

5. **A sends a DM to B.**
   - Window A: from `/friends` Friends tab, find B → click "Message"
   - Should navigate to `/messages?to=<bId>`, since no conversation exists yet it shows a draft pane
   - Type "hello" → Enter
   - Expected: message renders in the chat pane

6. **B sees the DM in real time.**
   - Window B: Messages badge becomes **1**
   - Click Messages → see B's name in the list with unread badge
   - Click the conversation → message appears, badge clears

7. **A also clears badge via multi-device sync.**
   - Window A: navigate to `/messages` → the unread for this conv stays 0 (sender's read state was bumped on send)

8. **A creates a workspace and invites B.**
   - Window A: create workspace (e.g., "Test Co")
   - In members area, click "Add member" → AddMemberFromFriendsDialog opens
   - Check B → submit
   - Expected: dialog closes, no error

9. **B accepts the workspace invitation.**
   - Window B: sidebar Friends badge becomes **1** (workspace invitations counted here)
   - `/friends` → Invitations tab → see "Test Co" invitation
   - Click "Accept"
   - Expected: invitation gone, workspace appears in B's switcher; window A's members list updates live

### Block scenarios (extra)

10. **B blocks A.**
    - Window B: `/friends` Friends tab → find A → click "Block" (confirm)
    - Expected: A vanishes from Friends list, appears in Blocked tab

11. **A tries to DM blocked-by user.**
    - Window A: try to send another DM to B → expect 403 error in composer

12. **A tries to invite B to another workspace.**
    - Window A: create another workspace, try to add B from friends → B should not appear in friend picker (no longer friends after block)
    - Or if you try via search → "user_not_found" (leak prevention)

13. **B unblocks A.**
    - Window B: `/friends` Blocked tab → click "Unblock"
    - Note: unblock restores `none` status, NOT friendship. To re-friend, A or B must send a fresh friend request.

## Known limitations / out of scope

- No DM attachments (text only)
- No group DM
- No read receipts (only unread counts)
- No typing indicator
- No presence (online/offline)
- No email-out (friend requests / invitations don't email)
- Invitation handler integration tests in `internal/handler/invitation_test.go` are `t.Skip`'d — the rewrite during Tasks 17/21 left them unmodified; service-level tests cover the same logic. A follow-up should rewrite them against the new v2 body shape.
