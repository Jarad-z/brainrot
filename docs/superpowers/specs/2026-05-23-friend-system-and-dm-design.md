# Friend System, Workspace Invitation v2, and Direct Messages — Design

**Date**: 2026-05-23
**Status**: Approved (user-confirmed section-by-section)
**Authors**: brainstormed with Claude

## Context

Brainrot's social model today is workspace-scoped only: `workspace_member` with `owner/editor/viewer` roles, and `Workspace.InviteByEmail` immediately adds the matched user as a member. There is no platform-level relationship between users (no friend, follow, or block), no user-to-user messaging, and no "pending invitation" workflow.

The user wants stronger social affordances: add friends, search people by email, pull friends into workspaces (with the invitee's consent), and 1:1 text DM. The design below introduces four orthogonal resources — `user_relationship`, `workspace_invitation`, `conversation`, `direct_message` — plus a new `user` WS scope, and is the **authoritative system-level source for this feature**. Implementation lands in one cross-cutting branch but ships gated by completeness of each resource layer.

## Goals

- Bidirectional friendship with explicit accept/decline and block.
- Email-only exact-match user discovery (no name search).
- Workspace invitations require the inviter and invitee to be accepted friends; invitee must explicitly accept before joining.
- 1:1 text DM with unread badges and multi-device read-state sync.
- Two new platform-level routes — `/friends` and `/messages` — surfaced in the sidebar with live badges.

## Non-Goals (this iteration)

- DM attachments / images
- Group DM
- Read receipts, typing indicator, presence
- Email out (request / invitation notifications via SMTP)
- Address-book import
- Name-based or fuzzy user search
- Roles outside `owner/editor/viewer` in invitations
- Catch-up fetch of missed WS events (page refresh suffices, matches current app behavior)

## Decisions Already Locked

| Question | Decision |
|---|---|
| Friend model | Bidirectional consent + block |
| Pull friend into workspace | Pick from friends list + invitee must accept pending invitation |
| DM scope | Text only + unread badges |
| User discovery | Email exact-match only |
| Notification surface | Standalone `/friends` and `/messages` pages, sidebar entries with badges |
| Invitation role | `owner`, `editor`, `viewer` all permitted |
| Unread counts | Computed live, no denormalized counter |
| Invitation history | Not preserved — `decided` deletes the row |
| Block notification to blockee | Silent (no event) |
| DM history on unfriend | Retained, but `Send` rejected |
| Inviting a user who blocked you | Explicit `409 invitee_blocked_inviter` ("user has declined to receive invitations from you"), not a fake 404 |
| ChatPane reuse | New pure-DM `ChatPane`, not reuse of task `MessageList` |
| AddMemberModal | Replace outright (delete old modal + `inviteByEmail`) |
| Workspace-invitation entry points | Only `/friends` Invitations tab |

## Data Model

New migration `migrations/000009_friend_dm.up.sql` adds four tables. Existing tables are untouched.

```sql
-- 1) Friendship + block in one table, normalized pair key
CREATE TABLE user_relationship (
    user_lo         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    user_hi         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    status          TEXT NOT NULL CHECK (status IN ('pending','accepted','blocked')),
    -- pending: actor_id = requester
    -- blocked: actor_id = blocker
    -- accepted: actor_id = whoever accepted (informational)
    actor_id        UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (user_lo < user_hi),
    PRIMARY KEY (user_lo, user_hi)
);
CREATE INDEX idx_user_relationship_hi ON user_relationship(user_hi);

-- 2) Workspace invitation (pending-only; decided rows are deleted)
CREATE TABLE workspace_invitation (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    invitee_user_id UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    inviter_user_id UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    role            TEXT NOT NULL CHECK (role IN ('owner','editor','viewer')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, invitee_user_id)
);
CREATE INDEX idx_ws_invitation_invitee ON workspace_invitation(invitee_user_id);

-- 3) Lazy-created 1:1 conversation
CREATE TABLE conversation (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_lo         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    user_hi         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_message_at TIMESTAMPTZ,
    CHECK (user_lo < user_hi),
    UNIQUE (user_lo, user_hi)
);

-- 4) DM messages + per-user read-state pointer
CREATE TABLE direct_message (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID NOT NULL REFERENCES conversation(id) ON DELETE CASCADE,
    sender_id       UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    body            TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_dm_conv_created ON direct_message(conversation_id, created_at);

CREATE TABLE conversation_read_state (
    conversation_id UUID NOT NULL REFERENCES conversation(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    last_read_at    TIMESTAMPTZ NOT NULL DEFAULT 'epoch',
    PRIMARY KEY (conversation_id, user_id)
);
```

`000009_friend_dm.down.sql` drops the four tables in FK-reverse order. No backfill needed — all tables start empty.

### Why these shapes

- **One relationship table** instead of `user_friend` + `user_block`: avoids contradictory states (a row in `friend` and a row in `block` for the same pair). `(user_lo, user_hi)` normalized via `LEAST/GREATEST` at write-time guarantees one row per pair.
- **`workspace_invitation` keeps only pending rows** (per user decision): `decided` deletes immediately. No audit history retained this iteration; if needed later, soft-delete or a separate audit table can be added without schema disruption.
- **`conversation` has `last_message_at`** to avoid joining `direct_message` for the (very frequent) DM-list-page query.
- **`unread_count` is computed**: `SELECT COUNT(*) FROM direct_message WHERE conversation_id=$1 AND sender_id != $2 AND created_at > (SELECT last_read_at FROM conversation_read_state WHERE conversation_id=$1 AND user_id=$2)`. Denormalizing would require write amplification at every send + every mark-read; not worth it at this scale.

## Service Layer

### `service/friend.go` (new)

```go
type Friend struct { pool *pgxpool.Pool; q *dbgen.Queries; bus *events.Bus }

// Errors
var (
    ErrSelfTarget       = errors.New("friend: cannot target self")
    ErrAlreadyFriends   = errors.New("friend: already friends")
    ErrRequestExists    = errors.New("friend: request already pending")
    ErrBlockedByMe      = errors.New("friend: target is blocked by you")
    ErrBlockedByPeer    = errors.New("friend: blocked by peer")
    ErrNotFriends       = errors.New("friend: not friends")
)

// Methods
SearchUserByEmail(ctx, callerID, email) (UserSummary, error)
SendRequest(ctx, fromID, toID) error
ListPendingRequests(ctx, userID) ([]PendingRequest, error)
AcceptRequest(ctx, userID, fromID) error
DeclineRequest(ctx, userID, fromID) error
ListFriends(ctx, userID) ([]FriendSummary, error)
RemoveFriend(ctx, userID, otherID) error
Block(ctx, userID, otherID) error
Unblock(ctx, userID, otherID) error
```

`UserSummary` fields: `id, name, avatar_url, relationship_status` where `relationship_status ∈ {none, pending_outgoing, pending_incoming, accepted, blocked_by_me, blocked_by_them}`.

**Invariants enforced in service**:
- `SearchUserByEmail` returns `ErrUserNotFound` if the target has blocked the caller — leakage prevention.
- `SendRequest` rejects self, already-accepted, existing-pending, or either side blocking.
- `AcceptRequest` lazily creates the `conversation` row. `Send` also lazy-creates if missing (defensive for any path that bypasses `AcceptRequest`, e.g., backfilled data) — `UNIQUE(user_lo, user_hi)` guarantees idempotency.
- `Block` performs three actions atomically: upsert `user_relationship` to `blocked`, delete any `workspace_invitation` rows the blocked user has sent to the blocker, and delete any rows the blocker has sent to the blocked user. **No events** are emitted for any of these — `workspace.invitation.revoked` is intentionally suppressed when the cause is block (otherwise the blockee would learn they were blocked). The blocker's own UI updates via the response to the `Block` REST call, not via WS.
- `RemoveFriend` deletes the relationship row but keeps `conversation` + `direct_message` history.

### `service/conversation.go` (new)

```go
type Conversation struct { pool, q, bus, friend *Friend }

EnsureConversation(ctx, userA, userB) (Conversation, error)
ListConversations(ctx, userID) ([]ConvSummary, error)
GetMessages(ctx, userID, convID, before time.Time, limit int) ([]DirectMessage, error)
Send(ctx, senderID, peerID, body string) (DirectMessage, error)
MarkRead(ctx, userID, convID, upTo time.Time) error
```

`ConvSummary` includes `id, peer{id,name,avatar_url}, last_message_preview, last_message_at, unread_count`.

**Invariants**:
- `Send` requires `accepted` friendship and neither side blocking. Transaction: insert `direct_message`, update `conversation.last_message_at`, upsert sender's `read_state.last_read_at = now()`, then emit `dm.sent` to both peers' user scopes.
- `MarkRead` upserts `last_read_at = max(stored, upTo)` (monotonic), emits `dm.read` to the caller's own user scope only (for multi-device badge sync).
- `GetMessages` permits reading history even after unfriend (RBAC = membership in the conversation pair).

### `service/workspace_invitation.go` (new)

```go
type WorkspaceInvitation struct { pool, q, bus, ws *Workspace, friend *Friend }

CreateInvitation(ctx, wsID, inviterID, inviteeID uuid.UUID, role string) error
ListIncomingInvitations(ctx, userID uuid.UUID) ([]InvitationView, error)
ListWorkspaceInvitations(ctx, wsID, callerID uuid.UUID) ([]InvitationView, error)
AcceptInvitation(ctx, invID, userID uuid.UUID) error
DeclineInvitation(ctx, invID, userID uuid.UUID) error
RevokeInvitation(ctx, invID, callerID uuid.UUID) error
```

**Invariants**:
- `CreateInvitation` requires caller to be the workspace owner (`ws.requireRole(RoleOwner)`), inviter and invitee to be accepted friends, invitee not already a member, and invitee has not blocked inviter (else `ErrBlockedByInvitee` → wire `409 invitee_blocked_inviter`).
- `AcceptInvitation` is transactional: `AddMember(ws_id, invitee_id, role)` + `DELETE FROM workspace_invitation WHERE id=...`. Emits `workspace.invitation.accepted` to both the inviter's user scope and the workspace scope.
- `DeclineInvitation` / `RevokeInvitation` delete the row and emit corresponding events.

### Changes to existing `service/workspace.go`

- **Delete** `Workspace.InviteByEmail` (semantics replaced by `WorkspaceInvitation.CreateInvitation`).
- **Keep** `Workspace.AddMember` (the physical add operation, now called internally from `AcceptInvitation`). Add a comment indicating external callers should use the invitation flow.

## REST API

Routes follow `/api/v1/...` with the existing handler pattern (thin adapter, JSON in/out, session middleware).

```
# User search
POST   /api/v1/users/search                       body: {email}
       → 200 {id, name, avatar_url, relationship_status} | 404

# Friends
GET    /api/v1/friends                            → [FriendSummary]
GET    /api/v1/friends/requests                   → [PendingRequest]
POST   /api/v1/friends/requests                   body: {to_user_id}
PATCH  /api/v1/friends/requests/{from_user_id}    body: {action: "accept"|"decline"}
DELETE /api/v1/friends/{user_id}                  → unfriend
POST   /api/v1/friends/{user_id}/block
DELETE /api/v1/friends/{user_id}/block            → unblock

# Workspace invitations (v2; breaking change to old endpoint)
POST   /api/v1/workspaces/{ws_id}/invitations     body: {invitee_user_id, role}
GET    /api/v1/workspaces/{ws_id}/invitations     → owner-only list of pending
DELETE /api/v1/workspaces/{ws_id}/invitations/{inv_id}  → revoke
GET    /api/v1/invitations                        → caller's incoming invitations
PATCH  /api/v1/invitations/{inv_id}               body: {action: "accept"|"decline"}

# DMs
GET    /api/v1/conversations                      → [ConvSummary]
GET    /api/v1/conversations/{conv_id}/messages?before=&limit=
POST   /api/v1/conversations                      body: {peer_user_id, body}
POST   /api/v1/conversations/{conv_id}/read       body: {up_to: ISO8601}
```

**Breaking change**: the existing `POST /api/v1/workspaces/{ws_id}/invitations` body shape changes from `{email, role}` to `{invitee_user_id, role}`. Single-developer stage allows hard replacement; `docs/API.md` must call this out at the top of the invitation section.

**Error codes**:
- `409 already_blocked` — caller has blocked target and tries to send request
- `409 invitee_blocked_inviter` — invitee has blocked inviter; surfaced as "user has declined to receive invitations from you"
- `403 not_friends` — DM target is not an accepted friend
- `403 blocked` — DM target is blocked by either side
- `404 user_not_found` — also returned when target has blocked caller (leakage prevention)

## WebSocket

### New scope

`realtime/scopes.go` adds:
```go
const ScopeUser = "user"
```

The browser hub auto-subscribes the authenticated user to `Scope{Name: ScopeUser, ID: userID}` on connection; existing `ScopeWorkspace/Project/Task` joins are unchanged and additive.

### New event types

`events/types.go` appends:
```go
const (
    FriendRequestSent     = "friend.request.sent"     // → peer
    FriendRequestAccepted = "friend.request.accepted" // → requester
    FriendRequestDeclined = "friend.request.declined" // → requester
    FriendRemoved         = "friend.removed"          // → other party
    // Block/unblock emit nothing (silent by design)

    WorkspaceInvitationCreated  = "workspace.invitation.created"
    WorkspaceInvitationAccepted = "workspace.invitation.accepted"
    WorkspaceInvitationDeclined = "workspace.invitation.declined"
    WorkspaceInvitationRevoked  = "workspace.invitation.revoked"

    DirectMessageSent = "dm.sent"  // → both participants
    ConversationRead  = "dm.read"  // → self only
)
```

### Payload examples

```jsonc
// dm.sent (delivered twice — once to each peer's user scope)
{
  "type": "dm.sent",
  "scope": "user",
  "id": "<recipient or sender user id>",
  "payload": {
    "conversation_id": "...",
    "message": { "id": "...", "sender_id": "...", "body": "...", "created_at": "..." }
  }
}

// workspace.invitation.created
{
  "type": "workspace.invitation.created",
  "scope": "user",
  "id": "<invitee>",
  "payload": {
    "invitation_id": "...",
    "workspace": {"id":"...","name":"...","slug":"..."},
    "inviter": {"id":"...","name":"..."},
    "role": "editor"
  }
}
```

Wire conventions: snake_case JSON (matching everything except the documented `EnqueuedRun` exception in `frontend/CLAUDE.md`). DM body is plain text — no base64-JSON encoding.

## Frontend

### New routes

```
/friends                   tabs: Friends | Requests | Invitations | Blocked
/messages                  split: conversation list | chat pane
/messages/{conversation_id}  deep link
```

Sidebar gets two new platform-level entries (Friends, Messages), each with a live badge.

### File layout

```
frontend/lib/api/
  friends.ts           # search, list, send/accept/decline req, remove, block/unblock
  invitations.ts       # incoming, accept, decline, list-for-ws, create, revoke
  conversations.ts     # list, messages, send, mark-read
  keys.ts              # +friend/invitation/conversation query keys

frontend/lib/ws/
  handlers.ts          # +friend.* / workspace.invitation.* / dm.* cases

frontend/app/(app)/
  friends/page.tsx
  friends/_components/{FriendsList,RequestsList,InvitationsList,BlockedList}.tsx
  messages/page.tsx
  messages/[convId]/page.tsx
  messages/_components/{ConversationList,ChatPane,ChatComposer}.tsx

frontend/components/
  user/UserAvatarChip.tsx
  user/UserSearchDialog.tsx
  workspace/AddMemberFromFriendsDialog.tsx   # replaces AddMemberModal

frontend/lib/stores/
  badges.ts            # global unread counts, WS-driven + hydrated on app boot
```

### Reuse and replacement

- **`ChatPane` is new**, not a refactor of `components/chat/MessageList.tsx`. The task chat dispatches by `parsed.type` (tool_use, permission_request, agent vs user) — DM only has plain user text. Reusing would require dead branches and a `dm` discriminator. Reuse instead happens at the bubble CSS layer and a stripped-down Tiptap base for `ChatComposer` (no mention extension).
- **`UserAvatarChip`** is extracted and applied retroactively to the workspace member panel's inline avatar rendering (small cleanup that falls naturally out of this work).
- **`AddMemberModal` is deleted**, along with the `inviteByEmail` client call. Callers move to `invitations.createInvitation({invitee_user_id, role})`. The new `AddMemberFromFriendsDialog` is a friend-picker + role select; if the user has no friends yet, it shows a small "Add friends in /friends" hint.

### WS handler additions

`lib/ws/handlers.ts` dispatches new event types to React Query cache invalidation + the badge store + a toast where appropriate. Pseudocode:

```ts
case 'friend.request.sent':
  qc.invalidate(friendKeys.requests());
  badges.bump('friendRequests');
  toast(...);

case 'dm.sent':
  qc.setQueryData(convKeys.messages(payload.conversation_id), prepend(payload.message));
  qc.invalidate(convKeys.list());
  if (currentRoute !== `/messages/${conv_id}` && payload.message.sender_id !== meId)
    badges.bumpConversation(payload.conversation_id);

case 'dm.read':
  badges.markReadByTime(payload.conversation_id, payload.last_read_at);
```

### Badge state

`lib/stores/badges.ts` holds `{friendRequests, workspaceInvitations, dm: { [convId]: count }}`. On app boot, parallel-fetch the three list endpoints and seed counts. WS events bump or decrement. Visiting `/friends`, `/messages/{id}`, etc., calls the corresponding `MarkRead` / no-op clear and lets `dm.read` (from server) keep multi-device consistent.

## Testing

### Backend

Run gates per `backend/CLAUDE.md`:
- `go test -short ./...` must pass
- code-reviewer agent on the diff before commit

**New test files**:
- `internal/service/friend_test.go`
- `internal/service/conversation_test.go`
- `internal/service/workspace_invitation_test.go`
- `internal/handler/friend_test.go`
- `internal/handler/conversation_test.go`
- (existing) `internal/handler/invitation_test.go` updated for new request body

**Critical scenarios** (must have explicit tests):
- Send-self / send to user who blocked me → `ErrUserNotFound` (leakage prevention)
- Block atomicity: blocker's outgoing + incoming pending invitations both cleared
- DM after unfriend: history readable, `Send` returns `ErrNotFriends`
- Unique `(workspace_id, invitee_user_id)` enforced for pending invitations
- `MarkRead` monotonicity: out-of-order calls don't move `last_read_at` backwards
- `Accept` workspace invitation is transactional (no orphan `workspace_member` if delete fails)
- WS subscriber on `user` scope receives `dm.sent` when peer sends

### Frontend

Run gates per `frontend/CLAUDE.md`:
- `pnpm typecheck && pnpm lint && pnpm test`

**New test files**:
- `lib/api/friends.test.ts`, `invitations.test.ts`, `conversations.test.ts`
- `lib/ws/handlers.test.ts` (extended)
- `lib/stores/badges.test.ts`

No E2E this iteration (no Playwright harness in the project yet).

### End-to-end smoke (manual, two browser windows)

Following root `CLAUDE.md` startup steps for the desktop stack:

1. Register A and B.
2. A in `/friends` searches B's email → sends request → B's Friends badge updates in real time.
3. B accepts in Requests tab → A receives toast; both lists show the other.
4. A enters `/messages`, opens B → sends "hi" → B's Messages badge increments live.
5. B opens conversation → badge clears → A's badge for this conv also clears via `dm.read`.
6. A in a workspace clicks "add member" → picks B → B's Invitations badge increments.
7. B accepts → workspace appears in B's list; A's member list updates live.
8. B blocks A → A's `Send` DM returns 403; A's invitation attempt in another ws returns 409 "user has declined to receive invitations from you".
9. B unblocks A → relationship returns to accepted; DM history remains visible to both.

## Migration & Rollout

- One migration: `migrations/000009_friend_dm.up.sql` / `.down.sql`.
- One breaking API change: `POST /workspaces/{ws_id}/invitations` body shape; both backend and frontend land in the same branch.
- No v1/v2 coexistence — single-developer stage permits hard replacement.
- `backend/docs/API.md` gets new sections (Friends, Workspace Invitations v2, Direct Messages) and a top-of-section breaking-change note.

## Cross-Cutting Implementation Order

Per root `CLAUDE.md` "When working across both sides":

1. Update `backend/docs/API.md` first.
2. Backend: migration → sqlc regen → service → handler → tests → code-reviewer → `go test -short ./...`.
3. Frontend: `lib/api/*` types → `lib/api/keys.ts` → `lib/ws/handlers.ts` → page routes → components → typecheck/lint/test.
4. Manual smoke per "End-to-end smoke" above before merging.
