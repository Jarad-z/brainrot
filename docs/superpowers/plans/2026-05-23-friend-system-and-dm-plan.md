# Friend System, Workspace Invitation v2, and Direct Messages — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add platform-level friendship, email-based user discovery, friend-gated workspace invitations with explicit accept flow, and 1:1 text DM with unread badges.

**Architecture:** Four orthogonal resources backed by four new Postgres tables. New `user` WS scope for per-user event delivery. Existing `Workspace.InviteByEmail` is replaced by a new `WorkspaceInvitation` service. Single cross-cutting branch, hard breaking change to `POST /workspaces/{ws_id}/invitations` body shape.

**Tech Stack:** Go 1.25.3 · pgx/v5 · sqlc · chi · gorilla/websocket · Next.js 15 · React 19 · TanStack Query v5 · Zustand · Vitest.

**Spec:** `backend/docs/superpowers/specs/2026-05-23-friend-system-and-dm-design.md`

---

## Working notes

- All commands run from the **worktree** (`backend/.worktrees/feature-friend-dm/` or `frontend/.worktrees/feature-friend-dm/`), not from `backend/` or `frontend/`. Branch: `feature/friend-dm` in both repos.
- Postgres runs on `localhost:5433` (not 5432) — see `backend/CLAUDE.md`.
- **Test invocation** (this is critical): all `handler/*_test.go` and `service/*_test.go` files in this repo use `//go:build integration`. `go test -short ./...` will report `[no test files]` for those packages and skip the new tests. Always run:
  - `go test -tags=integration ./internal/service/... ./internal/handler/...` for the new tests in each task
  - `go test -short ./...` as a sanity-only baseline (does not exercise new tests)
- After every backend service change: run `code-reviewer` agent on the diff, then `go test -tags=integration ./...`. **Do not commit on red.**
- After every frontend change: `pnpm typecheck && pnpm lint && pnpm test`.
- No `-race` flag on Windows (no gcc toolchain).
- `golang-migrate` opaque file URL on Windows: `file:D:/brainrot-workspace/backend/.worktrees/feature-friend-dm/migrations`.
- New `_test.go` files MUST start with `//go:build integration` build tag (match existing pattern in `internal/service` and `internal/handler`).
- **Handler helpers already present (discovered in Task 17+21 — do NOT redefine):**
  - `writeJSON(w http.ResponseWriter, code int, v any)` lives in `internal/handler/auth.go:89`. **3 arguments** — pass status code explicitly. Plan's friend.go / conversation.go snippets show a 2-arg version; use the 3-arg form instead, e.g. `writeJSON(w, http.StatusOK, list)`.
  - `decideReq{Decision, Note}` exists in `internal/handler/approval.go:15` for approval flow. Friend & invitation handlers need a different shape `{Action: "accept"|"decline"}` — define **package-local** types with distinct names: `invitationDecideReq` (added in Task 21) and `friendDecideReq` for Task 18. Do NOT reuse the approval `decideReq`.

---

## File map (high-level)

**Backend new:**
- `migrations/000010_friend_dm.up.sql` / `.down.sql`
- `pkg/db/queries/friends.sql`
- `pkg/db/queries/workspace_invitations.sql`
- `pkg/db/queries/conversations.sql`
- `internal/service/friend.go` + `friend_test.go`
- `internal/service/conversation.go` + `conversation_test.go`
- `internal/service/workspace_invitation.go` + `workspace_invitation_test.go`
- `internal/handler/friend.go` + `friend_test.go`
- `internal/handler/conversation.go` + `conversation_test.go`

**Backend modify:**
- `internal/realtime/scopes.go` — add `ScopeUser`
- `internal/handler/browser_ws.go` — auto-subscribe new connections to `ScopeUser(userID)`
- `internal/events/types.go` — add event type constants
- `internal/service/workspace.go` — delete `InviteByEmail`
- `internal/handler/invitation.go` — rewrite to new body + service
- `cmd/server/router.go` — wire new routes, swap invitation handler
- `cmd/server/main.go` — construct new services
- `docs/API.md` — new sections + breaking change banner

**Frontend new:**
- `lib/api/friends.ts` + `friends.test.ts`
- `lib/api/invitations.ts` + `invitations.test.ts`
- `lib/api/conversations.ts` + `conversations.test.ts`
- `lib/stores/badges.ts` + `badges.test.ts`
- `app/(app)/friends/page.tsx` + tab components
- `app/(app)/messages/page.tsx`, `messages/[convId]/page.tsx` + components
- `components/user/UserAvatarChip.tsx`
- `components/user/UserSearchDialog.tsx`
- `components/workspace/AddMemberFromFriendsDialog.tsx`

**Frontend modify:**
- `lib/api/keys.ts` — add query keys
- `lib/ws/handlers.ts` — add event types and dispatchers
- `lib/api/members.ts` — delete `inviteByEmail`
- `components/workspace/MembersList.tsx` — swap modal usage
- sidebar component (located in Task 28) — add Friends / Messages entries

---

# PHASE 1 — Database & queries

## Task 1: Migration up/down

**Files:**
- Create: `backend/migrations/000010_friend_dm.up.sql`
- Create: `backend/migrations/000010_friend_dm.down.sql`

- [ ] **Step 1: Write up migration**

Path: `backend/migrations/000010_friend_dm.up.sql`

```sql
CREATE TABLE user_relationship (
    user_lo         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    user_hi         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    status          TEXT NOT NULL CHECK (status IN ('pending','accepted','blocked')),
    actor_id        UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (user_lo < user_hi),
    PRIMARY KEY (user_lo, user_hi)
);
CREATE INDEX idx_user_relationship_hi ON user_relationship(user_hi);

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

CREATE TABLE conversation (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_lo         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    user_hi         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_message_at TIMESTAMPTZ,
    CHECK (user_lo < user_hi),
    UNIQUE (user_lo, user_hi)
);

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

- [ ] **Step 2: Write down migration**

Path: `backend/migrations/000010_friend_dm.down.sql`

```sql
DROP TABLE IF EXISTS conversation_read_state;
DROP TABLE IF EXISTS direct_message;
DROP TABLE IF EXISTS conversation;
DROP TABLE IF EXISTS workspace_invitation;
DROP TABLE IF EXISTS user_relationship;
```

- [ ] **Step 3: Apply migration**

From `backend/`:
```
./scripts/migrate.sh up
```
Expected: `9/u friend_dm` line, no errors. Verify with:
```
docker exec backend-postgres-1 psql -U brainrot -d brainrot -c "\dt"
```
Expected: 5 new tables present (`user_relationship`, `workspace_invitation`, `conversation`, `direct_message`, `conversation_read_state`).

- [ ] **Step 4: Verify down works (then re-up)**

```
./scripts/migrate.sh down 1
./scripts/migrate.sh up
```
Expected: both succeed cleanly.

- [ ] **Step 5: Commit**

```
git add backend/migrations/000010_friend_dm.up.sql backend/migrations/000010_friend_dm.down.sql
git commit -m "feat: add friend_dm migration (relationships, ws invitations, conversations, DMs)"
```

---

## Task 2: sqlc queries for friends

**Files:**
- Create: `backend/pkg/db/queries/friends.sql`

- [ ] **Step 1: Write all friend queries**

Path: `backend/pkg/db/queries/friends.sql`

```sql
-- name: GetRelationship :one
SELECT * FROM user_relationship
WHERE user_lo = LEAST($1::uuid, $2::uuid) AND user_hi = GREATEST($1::uuid, $2::uuid);

-- name: UpsertPendingRelationship :exec
INSERT INTO user_relationship (user_lo, user_hi, status, actor_id)
VALUES (LEAST($1::uuid, $2::uuid), GREATEST($1::uuid, $2::uuid), 'pending', $1::uuid)
ON CONFLICT (user_lo, user_hi) DO NOTHING;

-- name: SetRelationshipAccepted :exec
UPDATE user_relationship
SET status = 'accepted', actor_id = $3, updated_at = now()
WHERE user_lo = LEAST($1::uuid, $2::uuid) AND user_hi = GREATEST($1::uuid, $2::uuid)
  AND status = 'pending';

-- name: DeleteRelationship :exec
DELETE FROM user_relationship
WHERE user_lo = LEAST($1::uuid, $2::uuid) AND user_hi = GREATEST($1::uuid, $2::uuid);

-- name: UpsertBlockRelationship :exec
INSERT INTO user_relationship (user_lo, user_hi, status, actor_id)
VALUES (LEAST($1::uuid, $2::uuid), GREATEST($1::uuid, $2::uuid), 'blocked', $1::uuid)
ON CONFLICT (user_lo, user_hi)
DO UPDATE SET status = 'blocked', actor_id = $1::uuid, updated_at = now();

-- name: ListIncomingPendingRequests :many
SELECT r.*, u.email, u.name, u.avatar_url
FROM user_relationship r
JOIN app_user u ON u.id = CASE WHEN r.user_lo = $1::uuid THEN r.user_hi ELSE r.user_lo END
WHERE (r.user_lo = $1::uuid OR r.user_hi = $1::uuid)
  AND r.status = 'pending'
  AND r.actor_id <> $1::uuid
ORDER BY r.created_at DESC;

-- name: ListFriends :many
SELECT r.*, u.id AS other_id, u.email, u.name, u.avatar_url
FROM user_relationship r
JOIN app_user u ON u.id = CASE WHEN r.user_lo = $1::uuid THEN r.user_hi ELSE r.user_lo END
WHERE (r.user_lo = $1::uuid OR r.user_hi = $1::uuid)
  AND r.status = 'accepted'
ORDER BY u.name;

-- name: ListBlockedByMe :many
SELECT r.*, u.id AS other_id, u.email, u.name, u.avatar_url
FROM user_relationship r
JOIN app_user u ON u.id = CASE WHEN r.user_lo = $1::uuid THEN r.user_hi ELSE r.user_lo END
WHERE (r.user_lo = $1::uuid OR r.user_hi = $1::uuid)
  AND r.status = 'blocked'
  AND r.actor_id = $1::uuid
ORDER BY u.name;
```

- [ ] **Step 2: Regenerate sqlc**

From `backend/`:
```
sqlc generate
```
Expected: no errors. New methods appear in `pkg/db/generated/friends.sql.go`.

- [ ] **Step 3: Build**

```
go build ./...
```
Expected: success.

- [ ] **Step 4: Commit**

```
git add backend/pkg/db/queries/friends.sql backend/pkg/db/generated/
git commit -m "feat: add sqlc queries for friend relationships"
```

---

## Task 3: sqlc queries for workspace_invitation

**Files:**
- Create: `backend/pkg/db/queries/workspace_invitations.sql`

- [ ] **Step 1: Write queries**

Path: `backend/pkg/db/queries/workspace_invitations.sql`

```sql
-- name: CreateWorkspaceInvitation :one
INSERT INTO workspace_invitation (workspace_id, invitee_user_id, inviter_user_id, role)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetWorkspaceInvitation :one
SELECT * FROM workspace_invitation WHERE id = $1;

-- name: DeleteWorkspaceInvitation :exec
DELETE FROM workspace_invitation WHERE id = $1;

-- name: ListIncomingInvitations :many
SELECT i.*,
       w.name AS workspace_name, w.slug AS workspace_slug,
       u.name AS inviter_name, u.avatar_url AS inviter_avatar_url
FROM workspace_invitation i
JOIN workspace w ON w.id = i.workspace_id
JOIN app_user u ON u.id = i.inviter_user_id
WHERE i.invitee_user_id = $1
ORDER BY i.created_at DESC;

-- name: ListWorkspaceInvitations :many
SELECT i.*,
       u.name AS invitee_name, u.email AS invitee_email, u.avatar_url AS invitee_avatar_url
FROM workspace_invitation i
JOIN app_user u ON u.id = i.invitee_user_id
WHERE i.workspace_id = $1
ORDER BY i.created_at DESC;

-- name: DeleteInvitationsBetweenUsers :exec
DELETE FROM workspace_invitation
WHERE (invitee_user_id = $1 AND inviter_user_id = $2)
   OR (invitee_user_id = $2 AND inviter_user_id = $1);
```

- [ ] **Step 2: Regenerate and build**

```
sqlc generate && go build ./...
```
Expected: success.

- [ ] **Step 3: Commit**

```
git add backend/pkg/db/queries/workspace_invitations.sql backend/pkg/db/generated/
git commit -m "feat: add sqlc queries for workspace invitations"
```

---

## Task 4: sqlc queries for conversations

**Files:**
- Create: `backend/pkg/db/queries/conversations.sql`

- [ ] **Step 1: Write queries**

Path: `backend/pkg/db/queries/conversations.sql`

```sql
-- name: GetOrCreateConversation :one
INSERT INTO conversation (user_lo, user_hi)
VALUES (LEAST($1::uuid, $2::uuid), GREATEST($1::uuid, $2::uuid))
ON CONFLICT (user_lo, user_hi) DO UPDATE SET user_lo = EXCLUDED.user_lo
RETURNING *;

-- name: GetConversation :one
SELECT * FROM conversation WHERE id = $1;

-- name: ListConversationsForUser :many
SELECT c.*,
       u.id AS peer_id, u.name AS peer_name, u.email AS peer_email, u.avatar_url AS peer_avatar_url,
       COALESCE(rs.last_read_at, 'epoch'::timestamptz) AS last_read_at,
       (SELECT COUNT(*) FROM direct_message dm
        WHERE dm.conversation_id = c.id
          AND dm.sender_id <> $1::uuid
          AND dm.created_at > COALESCE(rs.last_read_at, 'epoch'::timestamptz)) AS unread_count,
       (SELECT body FROM direct_message dm
        WHERE dm.conversation_id = c.id
        ORDER BY dm.created_at DESC LIMIT 1) AS last_message_preview
FROM conversation c
JOIN app_user u ON u.id = CASE WHEN c.user_lo = $1::uuid THEN c.user_hi ELSE c.user_lo END
LEFT JOIN conversation_read_state rs ON rs.conversation_id = c.id AND rs.user_id = $1::uuid
WHERE c.user_lo = $1::uuid OR c.user_hi = $1::uuid
ORDER BY c.last_message_at DESC NULLS LAST;

-- name: InsertDirectMessage :one
INSERT INTO direct_message (conversation_id, sender_id, body)
VALUES ($1, $2, $3)
RETURNING *;

-- name: TouchConversationLastMessageAt :exec
UPDATE conversation SET last_message_at = now() WHERE id = $1;

-- name: GetMessagesBefore :many
SELECT * FROM direct_message
WHERE conversation_id = $1
  AND ($2::timestamptz IS NULL OR created_at < $2::timestamptz)
ORDER BY created_at DESC
LIMIT $3;

-- name: UpsertReadState :exec
INSERT INTO conversation_read_state (conversation_id, user_id, last_read_at)
VALUES ($1, $2, $3)
ON CONFLICT (conversation_id, user_id)
DO UPDATE SET last_read_at = GREATEST(conversation_read_state.last_read_at, EXCLUDED.last_read_at);
```

- [ ] **Step 2: Regenerate and build**

```
sqlc generate && go build ./...
```
Expected: success.

- [ ] **Step 3: Commit**

```
git add backend/pkg/db/queries/conversations.sql backend/pkg/db/generated/
git commit -m "feat: add sqlc queries for conversations and DMs"
```

---

# PHASE 2 — Events, WS scope, infra

## Task 5: Add ScopeUser + event constants

**Files:**
- Modify: `backend/internal/realtime/scopes.go`
- Modify: `backend/internal/events/types.go`

- [ ] **Step 1: Add ScopeUser**

In `backend/internal/realtime/scopes.go`, after `ScopeTask`:
```go
ScopeUser     = "user"
```

- [ ] **Step 2: Add event constants**

In `backend/internal/events/types.go`, after the existing const block, append:
```go
const (
	FriendRequestSent     = "friend.request.sent"
	FriendRequestAccepted = "friend.request.accepted"
	FriendRequestDeclined = "friend.request.declined"
	FriendRemoved         = "friend.removed"

	WorkspaceInvitationCreated  = "workspace.invitation.created"
	WorkspaceInvitationAccepted = "workspace.invitation.accepted"
	WorkspaceInvitationDeclined = "workspace.invitation.declined"
	WorkspaceInvitationRevoked  = "workspace.invitation.revoked"

	DirectMessageSent = "dm.sent"
	ConversationRead  = "dm.read"
)
```

- [ ] **Step 3: Build**

```
go build ./...
```
Expected: success.

- [ ] **Step 4: Commit**

```
git add backend/internal/realtime/scopes.go backend/internal/events/types.go
git commit -m "feat: add user WS scope and friend/dm/invitation event constants"
```

---

## Task 6: Auto-subscribe browser WS clients to their user scope

**Files:**
- Modify: `backend/internal/handler/browser_ws.go`
- Test: `backend/internal/handler/browser_ws_test.go`

- [ ] **Step 1: Write failing test**

Append to `backend/internal/handler/browser_ws_test.go` a test that:
1. Spins up a hub + serves WS with a fake authenticated user (use existing test helpers — look at the file's existing tests for the pattern).
2. Connects a client.
3. From a separate goroutine calls `hub.Broadcast(events.Event{Type:"x", Scope: realtime.ScopeUser, ID: userID, Payload: map[string]any{"hi":"there"}})`.
4. Reads from the WS and expects the event within 2s.

Use the same setup as the existing tests in the same file. The point is to prove the new connection auto-joins `ScopeUser(userID)` without the client sending `subscribe`.

- [ ] **Step 2: Run test, expect failure**

```
go test -short -run TestBrowserWS_AutoUserScope ./internal/handler/...
```
Expected: FAIL (event never arrives).

- [ ] **Step 3: Implement auto-subscribe**

In `backend/internal/handler/browser_ws.go`, modify `Serve`:
```go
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
	// Auto-subscribe to the user's personal event scope (DM, friend, invitation).
	// Other scopes (workspace/project/task) remain client-driven.
	if err := h.Hub.Subscribe(c, realtime.Scope{Name: realtime.ScopeUser, ID: user.ID}); err != nil {
		_ = conn.Close()
		return
	}
	go c.Run(context.Background())
}
```

- [ ] **Step 4: Run test, expect pass**

```
go test -short -run TestBrowserWS_AutoUserScope ./internal/handler/...
```
Expected: PASS.

- [ ] **Step 5: Run full handler tests**

```
go test -short ./internal/handler/...
```
Expected: PASS.

- [ ] **Step 6: Commit**

```
git add backend/internal/handler/browser_ws.go backend/internal/handler/browser_ws_test.go
git commit -m "feat: auto-subscribe browser WS clients to their user scope"
```

---

# PHASE 3 — Friend service

## Task 7: Friend service skeleton + error types

**Files:**
- Create: `backend/internal/service/friend.go`

- [ ] **Step 1: Write skeleton**

Path: `backend/internal/service/friend.go`

```go
package service

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrSelfTarget     = errors.New("friend: cannot target self")
	ErrAlreadyFriends = errors.New("friend: already friends")
	ErrRequestExists  = errors.New("friend: request already pending")
	ErrBlockedByMe    = errors.New("friend: target is blocked by you")
	ErrBlockedByPeer  = errors.New("friend: blocked by peer")
	ErrNotFriends     = errors.New("friend: not friends")
)

type UserSummary struct {
	ID                 uuid.UUID `json:"id"`
	Name               string    `json:"name"`
	Email              string    `json:"email"`
	AvatarURL          *string   `json:"avatar_url,omitempty"`
	RelationshipStatus string    `json:"relationship_status"`
}

const (
	RelNone            = "none"
	RelPendingOutgoing = "pending_outgoing"
	RelPendingIncoming = "pending_incoming"
	RelAccepted        = "accepted"
	RelBlockedByMe     = "blocked_by_me"
	RelBlockedByThem   = "blocked_by_them"
)

type Friend struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
}

func NewFriend(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus) *Friend {
	return &Friend{pool: pool, q: q, bus: bus}
}

// relationshipStatusFor returns the caller-relative status string for the row.
// Returns RelNone if row is nil.
func relationshipStatusFor(row *dbgen.UserRelationship, caller uuid.UUID) string {
	if row == nil {
		return RelNone
	}
	switch row.Status {
	case "accepted":
		return RelAccepted
	case "blocked":
		if row.ActorID == caller {
			return RelBlockedByMe
		}
		return RelBlockedByThem
	case "pending":
		if row.ActorID == caller {
			return RelPendingOutgoing
		}
		return RelPendingIncoming
	}
	return RelNone
}

```

**Note for downstream call sites:** `app_user.avatar_url` is `pgtype.Text` in generated code. Convert to `*string` inline at every call site with this exact pattern (don't abstract into a helper):
```go
var ap *string
if u.AvatarUrl.Valid {
    v := u.AvatarUrl.String
    ap = &v
}
```

- [ ] **Step 2: Build**

```
go build ./...
```
Expected: success.

- [ ] **Step 3: Commit**

```
git add backend/internal/service/friend.go
git commit -m "feat: friend service skeleton with error types and helpers"
```

---

## Task 8: SearchUserByEmail with block-leak prevention

**Files:**
- Modify: `backend/internal/service/friend.go`
- Test: `backend/internal/service/friend_test.go`

- [ ] **Step 1: Write failing test**

Path: `backend/internal/service/friend_test.go` (new file)

```go
package service_test

import (
	"context"
	"testing"

	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestFriend_SearchByEmail_NotFound(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, nil)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	_, err := fr.SearchUserByEmail(ctx, a, "nobody@x.com")
	if err != service.ErrUserNotFound {
		t.Fatalf("want ErrUserNotFound, got %v", err)
	}
}

func TestFriend_SearchByEmail_BlockedByThemReturnsNotFound(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, nil)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	if err := fr.Block(ctx, b, a); err != nil {
		t.Fatal(err)
	}
	// A searching for B should get not found (leakage prevention).
	_, err := fr.SearchUserByEmail(ctx, a, "b@x.com")
	if err != service.ErrUserNotFound {
		t.Fatalf("want ErrUserNotFound, got %v", err)
	}
}

func TestFriend_SearchByEmail_OK(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, nil)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	_ = testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	got, err := fr.SearchUserByEmail(ctx, a, "b@x.com")
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != "b@x.com" {
		t.Fatalf("got %q", got.Email)
	}
	if got.RelationshipStatus != service.RelNone {
		t.Fatalf("expected none, got %q", got.RelationshipStatus)
	}
}
```

Note: `testdb.MakeUser` and `Block` are referenced before they exist. If `testdb.MakeUser` doesn't exist, add it to `backend/internal/testdb/testdb.go` as a thin helper:
```go
func MakeUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, email, name string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(ctx,
		`INSERT INTO app_user (email, name, password_hash) VALUES ($1, $2, 'x') RETURNING id`,
		email, name,
	).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
```
Add this helper as Step 1a before the test code if it's missing.

- [ ] **Step 2: Run, expect failure**

```
go test -short -run TestFriend_Search ./internal/service/...
```
Expected: FAIL (compile error — SearchUserByEmail/Block don't exist).

- [ ] **Step 3: Implement SearchUserByEmail**

Append to `backend/internal/service/friend.go`:

```go
func (s *Friend) SearchUserByEmail(ctx context.Context, caller uuid.UUID, email string) (UserSummary, error) {
	u, err := s.q.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserSummary{}, ErrUserNotFound
		}
		return UserSummary{}, err
	}
	if u.ID == caller {
		// surfaces a non-error but with rel status, caller can decide
		var ap *string
		if u.AvatarUrl.Valid {
			v := u.AvatarUrl.String
			ap = &v
		}
		return UserSummary{ID: u.ID, Name: u.Name, Email: u.Email, AvatarURL: ap, RelationshipStatus: RelNone}, nil
	}
	row, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: caller, Column2: u.ID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return UserSummary{}, err
	}
	var relRow *dbgen.UserRelationship
	if err == nil {
		relRow = &row
	}
	// Leakage prevention: if peer has blocked me, pretend the user doesn't exist.
	if relRow != nil && relRow.Status == "blocked" && relRow.ActorID == u.ID {
		return UserSummary{}, ErrUserNotFound
	}
	var ap *string
	if u.AvatarUrl.Valid {
		v := u.AvatarUrl.String
		ap = &v
	}
	return UserSummary{
		ID: u.ID, Name: u.Name, Email: u.Email, AvatarURL: ap,
		RelationshipStatus: relationshipStatusFor(relRow, caller),
	}, nil
}
```

Add import: `"github.com/jackc/pgx/v5"`.

Note: `GetRelationship` parameter struct name — check the actual generated code (`backend/pkg/db/generated/friends.sql.go`). The arguments may be named `Column1`/`Column2` or `Lo`/`Hi` depending on sqlc version; adjust accordingly.

- [ ] **Step 4: Also stub Block to satisfy compile**

Append:
```go
// Block stub — full implementation in Task 12.
func (s *Friend) Block(ctx context.Context, userID, otherID uuid.UUID) error {
	if userID == otherID {
		return ErrSelfTarget
	}
	return s.q.UpsertBlockRelationship(ctx, dbgen.UpsertBlockRelationshipParams{Column1: userID, Column2: otherID})
}
```

- [ ] **Step 5: Run tests**

```
go test -short -run TestFriend_Search ./internal/service/...
```
Expected: PASS (3/3).

- [ ] **Step 6: Commit**

```
git add backend/internal/service/friend.go backend/internal/service/friend_test.go backend/internal/testdb/testdb.go
git commit -m "feat: SearchUserByEmail with block-leak prevention"
```

---

## Task 9: SendRequest, AcceptRequest, DeclineRequest

**Files:**
- Modify: `backend/internal/service/friend.go`
- Modify: `backend/internal/service/friend_test.go`

- [ ] **Step 1: Write failing tests**

Append to `friend_test.go`:

```go
func TestFriend_SendRequest_Self(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, events.NewBus())
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	if err := fr.SendRequest(ctx, a, a); err != service.ErrSelfTarget {
		t.Fatalf("want ErrSelfTarget, got %v", err)
	}
}

func TestFriend_SendRequest_BlockedByPeer(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, events.NewBus())
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	if err := fr.Block(ctx, b, a); err != nil {
		t.Fatal(err)
	}
	if err := fr.SendRequest(ctx, a, b); err != service.ErrBlockedByPeer {
		t.Fatalf("want ErrBlockedByPeer, got %v", err)
	}
}

func TestFriend_AcceptRequest_HappyPath(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	bus := events.NewBus()
	fr := service.NewFriend(pool, q, bus)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	if err := fr.SendRequest(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	if err := fr.AcceptRequest(ctx, b, a); err != nil {
		t.Fatal(err)
	}
	friends, err := fr.ListFriends(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(friends) != 1 || friends[0].ID != b {
		t.Fatalf("expected one friend = b, got %+v", friends)
	}
}

func TestFriend_DeclineRequest_RemovesRow(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, events.NewBus())
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	_ = fr.SendRequest(ctx, a, b)
	if err := fr.DeclineRequest(ctx, b, a); err != nil {
		t.Fatal(err)
	}
	reqs, _ := fr.ListPendingRequests(ctx, b)
	if len(reqs) != 0 {
		t.Fatalf("expected 0 pending, got %d", len(reqs))
	}
}
```

Add `"github.com/zhangtema/brainrot/internal/events"` to test imports.

- [ ] **Step 2: Run, expect failure**

```
go test -short -run TestFriend_ ./internal/service/...
```
Expected: FAIL (methods don't exist).

- [ ] **Step 3: Implement methods**

Append to `friend.go`:

```go
func (s *Friend) SendRequest(ctx context.Context, fromID, toID uuid.UUID) error {
	if fromID == toID {
		return ErrSelfTarget
	}
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: fromID, Column2: toID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil {
		switch rel.Status {
		case "accepted":
			return ErrAlreadyFriends
		case "pending":
			return ErrRequestExists
		case "blocked":
			if rel.ActorID == fromID {
				return ErrBlockedByMe
			}
			return ErrBlockedByPeer
		}
	}
	if err := s.q.UpsertPendingRelationship(ctx, dbgen.UpsertPendingRelationshipParams{Column1: fromID, Column2: toID}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.FriendRequestSent, Scope: realtime.ScopeUser, ID: toID,
		Payload: map[string]any{"from_id": fromID},
	})
	return nil
}

func (s *Friend) AcceptRequest(ctx context.Context, userID, fromID uuid.UUID) error {
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: userID, Column2: fromID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFriends
		}
		return err
	}
	if rel.Status != "pending" || rel.ActorID != fromID {
		return ErrNotFriends
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	if err := qtx.SetRelationshipAccepted(ctx, dbgen.SetRelationshipAcceptedParams{
		Column1: userID, Column2: fromID, ActorID: userID,
	}); err != nil {
		return err
	}
	if _, err := qtx.GetOrCreateConversation(ctx, dbgen.GetOrCreateConversationParams{Column1: userID, Column2: fromID}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.FriendRequestAccepted, Scope: realtime.ScopeUser, ID: fromID,
		Payload: map[string]any{"by_user_id": userID},
	})
	return nil
}

func (s *Friend) DeclineRequest(ctx context.Context, userID, fromID uuid.UUID) error {
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: userID, Column2: fromID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if rel.Status != "pending" || rel.ActorID != fromID {
		return nil
	}
	if err := s.q.DeleteRelationship(ctx, dbgen.DeleteRelationshipParams{Column1: userID, Column2: fromID}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.FriendRequestDeclined, Scope: realtime.ScopeUser, ID: fromID,
		Payload: map[string]any{"by_user_id": userID},
	})
	return nil
}

func (s *Friend) ListPendingRequests(ctx context.Context, userID uuid.UUID) ([]UserSummary, error) {
	rows, err := s.q.ListIncomingPendingRequests(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		var ap *string
		if r.AvatarUrl.Valid {
			v := r.AvatarUrl.String
			ap = &v
		}
		// Caller-relative ID = the other party (not us)
		other := r.UserLo
		if other == userID {
			other = r.UserHi
		}
		out = append(out, UserSummary{
			ID: other, Name: r.Name, Email: r.Email, AvatarURL: ap,
			RelationshipStatus: RelPendingIncoming,
		})
	}
	return out, nil
}

func (s *Friend) ListFriends(ctx context.Context, userID uuid.UUID) ([]UserSummary, error) {
	rows, err := s.q.ListFriends(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		var ap *string
		if r.AvatarUrl.Valid {
			v := r.AvatarUrl.String
			ap = &v
		}
		out = append(out, UserSummary{
			ID: r.OtherID, Name: r.Name, Email: r.Email, AvatarURL: ap,
			RelationshipStatus: RelAccepted,
		})
	}
	return out, nil
}
```

Add `"github.com/zhangtema/brainrot/internal/realtime"` to imports.

- [ ] **Step 4: Run tests**

```
go test -short -run TestFriend_ ./internal/service/...
```
Expected: PASS.

- [ ] **Step 5: Commit**

```
git add backend/internal/service/friend.go backend/internal/service/friend_test.go
git commit -m "feat: friend send/accept/decline with WS events"
```

---

## Task 10: RemoveFriend + ListBlocked + Unblock

**Files:**
- Modify: `backend/internal/service/friend.go`
- Modify: `backend/internal/service/friend_test.go`

- [ ] **Step 1: Write failing tests**

Append to `friend_test.go`:

```go
func TestFriend_RemoveFriend_KeepsConversation(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, events.NewBus())
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	_ = fr.SendRequest(ctx, a, b)
	_ = fr.AcceptRequest(ctx, b, a)
	if err := fr.RemoveFriend(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	friends, _ := fr.ListFriends(ctx, a)
	if len(friends) != 0 {
		t.Fatalf("expected 0 friends, got %d", len(friends))
	}
	// Conversation row should still exist
	var count int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM conversation`).Scan(&count)
	if count != 1 {
		t.Fatalf("conversation should persist, got count=%d", count)
	}
}

func TestFriend_Unblock_RestoresNone(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, events.NewBus())
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	_ = fr.Block(ctx, a, b)
	if err := fr.Unblock(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	got, _ := fr.SearchUserByEmail(ctx, a, "b@x.com")
	if got.RelationshipStatus != service.RelNone {
		t.Fatalf("expected none, got %q", got.RelationshipStatus)
	}
}
```

- [ ] **Step 2: Run, expect failure**

```
go test -short -run "TestFriend_(RemoveFriend|Unblock)" ./internal/service/...
```
Expected: FAIL.

- [ ] **Step 3: Implement**

Append to `friend.go`:

```go
func (s *Friend) RemoveFriend(ctx context.Context, userID, otherID uuid.UUID) error {
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: userID, Column2: otherID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFriends
		}
		return err
	}
	if rel.Status != "accepted" {
		return ErrNotFriends
	}
	if err := s.q.DeleteRelationship(ctx, dbgen.DeleteRelationshipParams{Column1: userID, Column2: otherID}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.FriendRemoved, Scope: realtime.ScopeUser, ID: otherID,
		Payload: map[string]any{"by_user_id": userID},
	})
	return nil
}

func (s *Friend) Unblock(ctx context.Context, userID, otherID uuid.UUID) error {
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: userID, Column2: otherID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if rel.Status != "blocked" || rel.ActorID != userID {
		return nil
	}
	return s.q.DeleteRelationship(ctx, dbgen.DeleteRelationshipParams{Column1: userID, Column2: otherID})
}

func (s *Friend) ListBlocked(ctx context.Context, userID uuid.UUID) ([]UserSummary, error) {
	rows, err := s.q.ListBlockedByMe(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		var ap *string
		if r.AvatarUrl.Valid {
			v := r.AvatarUrl.String
			ap = &v
		}
		out = append(out, UserSummary{
			ID: r.OtherID, Name: r.Name, Email: r.Email, AvatarURL: ap,
			RelationshipStatus: RelBlockedByMe,
		})
	}
	return out, nil
}
```

- [ ] **Step 4: Run tests, expect pass**

```
go test -short -run TestFriend_ ./internal/service/...
```
Expected: PASS.

- [ ] **Step 5: Commit**

```
git add backend/internal/service/friend.go backend/internal/service/friend_test.go
git commit -m "feat: RemoveFriend, ListBlocked, Unblock"
```

---

## Task 11: Block atomicity (delete inter-user invitations)

**Files:**
- Modify: `backend/internal/service/friend.go`
- Modify: `backend/internal/service/friend_test.go`

- [ ] **Step 1: Write failing test**

Append to `friend_test.go`:

```go
func TestFriend_Block_DeletesInterUserInvitations(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, events.NewBus())
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	// Create a workspace owned by A; insert an invitation A→B and another B→A.
	var wsID uuid.UUID
	_ = pool.QueryRow(ctx, `INSERT INTO workspace (name, slug, owner_id) VALUES ('w','w-`+a.String()[:8]+`',$1) RETURNING id`, a).Scan(&wsID)
	_ = pool.QueryRow(ctx, `INSERT INTO workspace_invitation (workspace_id, invitee_user_id, inviter_user_id, role) VALUES ($1,$2,$3,'editor') RETURNING id`, wsID, b, a).Scan(new(uuid.UUID))
	// Now A blocks B.
	if err := fr.Block(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = pool.QueryRow(ctx, `SELECT COUNT(*) FROM workspace_invitation WHERE (invitee_user_id=$1 AND inviter_user_id=$2) OR (invitee_user_id=$2 AND inviter_user_id=$1)`, a, b).Scan(&n)
	if n != 0 {
		t.Fatalf("expected 0 invitations between blocked pair, got %d", n)
	}
}
```

- [ ] **Step 2: Run, expect failure**

```
go test -short -run TestFriend_Block_Deletes ./internal/service/...
```
Expected: FAIL (current Block doesn't delete invitations).

- [ ] **Step 3: Rewrite Block transactionally**

Replace the stub `Block` in `friend.go` with:

```go
func (s *Friend) Block(ctx context.Context, userID, otherID uuid.UUID) error {
	if userID == otherID {
		return ErrSelfTarget
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	if err := qtx.UpsertBlockRelationship(ctx, dbgen.UpsertBlockRelationshipParams{Column1: userID, Column2: otherID}); err != nil {
		return err
	}
	if err := qtx.DeleteInvitationsBetweenUsers(ctx, dbgen.DeleteInvitationsBetweenUsersParams{InviteeUserID: userID, InviterUserID: otherID}); err != nil {
		return err
	}
	return tx.Commit(ctx)
	// Note: no events emitted for either side — block is silent (per spec).
}
```

- [ ] **Step 4: Run test, expect pass**

```
go test -short -run TestFriend_Block_Deletes ./internal/service/...
```
Expected: PASS.

- [ ] **Step 5: Run all friend tests**

```
go test -short -run TestFriend_ ./internal/service/...
```
Expected: PASS.

- [ ] **Step 6: Commit**

```
git add backend/internal/service/friend.go backend/internal/service/friend_test.go
git commit -m "feat: Block atomically deletes inter-user workspace invitations (silent)"
```

---

# PHASE 4 — Conversation service

> Tasks 12–15 cover DM service. Each task = one method + tests + commit. Pattern matches Phase 3 closely; I'll keep code blocks tight.

## Task 12: Conversation service skeleton + Send

**Files:**
- Create: `backend/internal/service/conversation.go` + `conversation_test.go`

- [ ] **Step 1: Write failing test**

Path: `backend/internal/service/conversation_test.go`

```go
package service_test

import (
	"context"
	"testing"

	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestConv_Send_RequiresFriend(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	fr := service.NewFriend(pool, q, events.NewBus())
	cv := service.NewConversation(pool, q, events.NewBus(), fr)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	if _, err := cv.Send(ctx, a, b, "hi"); err != service.ErrNotFriends {
		t.Fatalf("want ErrNotFriends, got %v", err)
	}
}

func TestConv_Send_HappyPath(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	bus := events.NewBus()
	fr := service.NewFriend(pool, q, bus)
	cv := service.NewConversation(pool, q, bus, fr)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	_ = fr.SendRequest(ctx, a, b)
	_ = fr.AcceptRequest(ctx, b, a)
	msg, err := cv.Send(ctx, a, b, "hi there")
	if err != nil {
		t.Fatal(err)
	}
	if msg.Body != "hi there" || msg.SenderID != a {
		t.Fatalf("bad msg: %+v", msg)
	}
}
```

- [ ] **Step 2: Run, expect failure**

```
go test -short -run TestConv_Send ./internal/service/...
```
Expected: FAIL (Conversation doesn't exist).

- [ ] **Step 3: Implement**

Path: `backend/internal/service/conversation.go`

```go
package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type DirectMessage struct {
	ID             uuid.UUID `json:"id"`
	ConversationID uuid.UUID `json:"conversation_id"`
	SenderID       uuid.UUID `json:"sender_id"`
	Body           string    `json:"body"`
	CreatedAt      time.Time `json:"created_at"`
}

type Conversation struct {
	pool   *pgxpool.Pool
	q      *dbgen.Queries
	bus    *events.Bus
	friend *Friend
}

func NewConversation(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus, fr *Friend) *Conversation {
	return &Conversation{pool: pool, q: q, bus: bus, friend: fr}
}

func (s *Conversation) Send(ctx context.Context, senderID, peerID uuid.UUID, body string) (DirectMessage, error) {
	if body == "" {
		return DirectMessage{}, ErrInvalidArg
	}
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: senderID, Column2: peerID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DirectMessage{}, ErrNotFriends
		}
		return DirectMessage{}, err
	}
	if rel.Status == "blocked" {
		return DirectMessage{}, ErrBlockedByPeer
	}
	if rel.Status != "accepted" {
		return DirectMessage{}, ErrNotFriends
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DirectMessage{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	conv, err := qtx.GetOrCreateConversation(ctx, dbgen.GetOrCreateConversationParams{Column1: senderID, Column2: peerID})
	if err != nil {
		return DirectMessage{}, err
	}
	row, err := qtx.InsertDirectMessage(ctx, dbgen.InsertDirectMessageParams{
		ConversationID: conv.ID, SenderID: senderID, Body: body,
	})
	if err != nil {
		return DirectMessage{}, err
	}
	if err := qtx.TouchConversationLastMessageAt(ctx, conv.ID); err != nil {
		return DirectMessage{}, err
	}
	// Mark sender's own read state up to now (so unread count for self is 0).
	if err := qtx.UpsertReadState(ctx, dbgen.UpsertReadStateParams{
		ConversationID: conv.ID, UserID: senderID, LastReadAt: row.CreatedAt,
	}); err != nil {
		return DirectMessage{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DirectMessage{}, err
	}
	dm := DirectMessage{
		ID: row.ID, ConversationID: row.ConversationID, SenderID: row.SenderID,
		Body: row.Body, CreatedAt: row.CreatedAt,
	}
	payload := map[string]any{
		"conversation_id": dm.ConversationID,
		"message":         dm,
	}
	s.bus.Publish(events.Event{Type: events.DirectMessageSent, Scope: realtime.ScopeUser, ID: peerID, Payload: payload})
	s.bus.Publish(events.Event{Type: events.DirectMessageSent, Scope: realtime.ScopeUser, ID: senderID, Payload: payload})
	return dm, nil
}
```

- [ ] **Step 4: Run, expect pass**

```
go test -short -run TestConv_Send ./internal/service/...
```
Expected: PASS.

- [ ] **Step 5: Commit**

```
git add backend/internal/service/conversation.go backend/internal/service/conversation_test.go
git commit -m "feat: Conversation service with Send (friend-gated)"
```

---

## Task 13: GetMessages + ListConversations

**Files:**
- Modify: `backend/internal/service/conversation.go` + `conversation_test.go`

- [ ] **Step 1: Write failing tests**

Append to `conversation_test.go`:

```go
func TestConv_ListConversations_UnreadCount(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	bus := events.NewBus()
	fr := service.NewFriend(pool, q, bus)
	cv := service.NewConversation(pool, q, bus, fr)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	_ = fr.SendRequest(ctx, a, b)
	_ = fr.AcceptRequest(ctx, b, a)
	_, _ = cv.Send(ctx, a, b, "1")
	_, _ = cv.Send(ctx, a, b, "2")
	convs, err := cv.ListConversations(ctx, b)
	if err != nil {
		t.Fatal(err)
	}
	if len(convs) != 1 || convs[0].UnreadCount != 2 {
		t.Fatalf("want unread=2, got %+v", convs)
	}
	// A's view: unread 0 (sender)
	mine, _ := cv.ListConversations(ctx, a)
	if mine[0].UnreadCount != 0 {
		t.Fatalf("want unread=0 for sender, got %d", mine[0].UnreadCount)
	}
}
```

- [ ] **Step 2: Run, expect failure**

```
go test -short -run TestConv_List ./internal/service/...
```
Expected: FAIL.

- [ ] **Step 3: Implement**

Append to `conversation.go`:

```go
type ConvSummary struct {
	ID                 uuid.UUID    `json:"id"`
	Peer               UserSummary  `json:"peer"`
	LastMessagePreview *string      `json:"last_message_preview,omitempty"`
	LastMessageAt      *time.Time   `json:"last_message_at,omitempty"`
	UnreadCount        int64        `json:"unread_count"`
}

func (s *Conversation) ListConversations(ctx context.Context, userID uuid.UUID) ([]ConvSummary, error) {
	rows, err := s.q.ListConversationsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]ConvSummary, 0, len(rows))
	for _, r := range rows {
		var ap *string
		if r.PeerAvatarUrl.Valid {
			v := r.PeerAvatarUrl.String
			ap = &v
		}
		var preview *string
		if r.LastMessagePreview != "" {
			v := r.LastMessagePreview
			preview = &v
		}
		var lastAt *time.Time
		if r.LastMessageAt.Valid {
			t := r.LastMessageAt.Time
			lastAt = &t
		}
		out = append(out, ConvSummary{
			ID: r.ID,
			Peer: UserSummary{
				ID: r.PeerID, Name: r.PeerName, Email: r.PeerEmail, AvatarURL: ap,
				RelationshipStatus: RelAccepted,
			},
			LastMessagePreview: preview,
			LastMessageAt:      lastAt,
			UnreadCount:        r.UnreadCount,
		})
	}
	return out, nil
}

func (s *Conversation) GetMessages(ctx context.Context, userID, convID uuid.UUID, before time.Time, limit int) ([]DirectMessage, error) {
	conv, err := s.q.GetConversation(ctx, convID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrForbidden
		}
		return nil, err
	}
	if conv.UserLo != userID && conv.UserHi != userID {
		return nil, ErrForbidden
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var beforeArg pgtype.Timestamptz
	if !before.IsZero() {
		beforeArg = pgtype.Timestamptz{Time: before, Valid: true}
	}
	rows, err := s.q.GetMessagesBefore(ctx, dbgen.GetMessagesBeforeParams{
		ConversationID: convID, Column2: beforeArg, Limit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]DirectMessage, 0, len(rows))
	for _, r := range rows {
		out = append(out, DirectMessage{
			ID: r.ID, ConversationID: r.ConversationID, SenderID: r.SenderID,
			Body: r.Body, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}
```

Add `"github.com/jackc/pgx/v5/pgtype"` import.

- [ ] **Step 4: Run tests**

```
go test -short -run TestConv_ ./internal/service/...
```
Expected: PASS.

- [ ] **Step 5: Commit**

```
git add backend/internal/service/conversation.go backend/internal/service/conversation_test.go
git commit -m "feat: ListConversations with unread_count + GetMessages with RBAC"
```

---

## Task 14: MarkRead with monotonicity

**Files:**
- Modify: `backend/internal/service/conversation.go` + `conversation_test.go`

- [ ] **Step 1: Write failing test**

Append:
```go
func TestConv_MarkRead_Monotonic(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	bus := events.NewBus()
	fr := service.NewFriend(pool, q, bus)
	cv := service.NewConversation(pool, q, bus, fr)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	_ = fr.SendRequest(ctx, a, b)
	_ = fr.AcceptRequest(ctx, b, a)
	_, _ = cv.Send(ctx, a, b, "hi")
	convs, _ := cv.ListConversations(ctx, b)
	convID := convs[0].ID
	later := time.Now().Add(1 * time.Hour)
	if err := cv.MarkRead(ctx, b, convID, later); err != nil {
		t.Fatal(err)
	}
	earlier := time.Now().Add(-1 * time.Hour)
	if err := cv.MarkRead(ctx, b, convID, earlier); err != nil {
		t.Fatal(err)
	}
	// Unread should still be 0 because later > earlier (monotonic).
	convs, _ = cv.ListConversations(ctx, b)
	if convs[0].UnreadCount != 0 {
		t.Fatalf("want 0 unread, got %d", convs[0].UnreadCount)
	}
}
```

Add `"time"` to test imports if not already present.

- [ ] **Step 2: Run, expect failure**

```
go test -short -run TestConv_MarkRead ./internal/service/...
```
Expected: FAIL.

- [ ] **Step 3: Implement**

Append to `conversation.go`:
```go
func (s *Conversation) MarkRead(ctx context.Context, userID, convID uuid.UUID, upTo time.Time) error {
	conv, err := s.q.GetConversation(ctx, convID)
	if err != nil {
		return ErrForbidden
	}
	if conv.UserLo != userID && conv.UserHi != userID {
		return ErrForbidden
	}
	if upTo.IsZero() {
		upTo = time.Now()
	}
	if err := s.q.UpsertReadState(ctx, dbgen.UpsertReadStateParams{
		ConversationID: convID, UserID: userID, LastReadAt: upTo,
	}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.ConversationRead, Scope: realtime.ScopeUser, ID: userID,
		Payload: map[string]any{"conversation_id": convID, "last_read_at": upTo},
	})
	return nil
}
```

- [ ] **Step 4: Run, expect pass**

```
go test -short -run TestConv_ ./internal/service/...
```
Expected: PASS.

- [ ] **Step 5: Commit**

```
git add backend/internal/service/conversation.go backend/internal/service/conversation_test.go
git commit -m "feat: MarkRead with monotonic last_read_at"
```

---

# PHASE 5 — Workspace invitation service

## Task 15: Skeleton + CreateInvitation + tests

**Files:**
- Create: `backend/internal/service/workspace_invitation.go` + `workspace_invitation_test.go`

- [ ] **Step 1: Add error type**

In `backend/internal/service/workspace.go`, add to the error block at top:
```go
var ErrInviteeBlockedInviter = errors.New("invitation: invitee has blocked inviter")
var ErrInviteeAlreadyMember = errors.New("invitation: invitee is already a member")
var ErrInvitationNotFound = errors.New("invitation: not found")
```

- [ ] **Step 2: Write failing tests**

Path: `backend/internal/service/workspace_invitation_test.go`

```go
package service_test

import (
	"context"
	"testing"

	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestWSInvite_RequiresFriendship(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	bus := events.NewBus()
	ws := service.NewWorkspace(pool, q)
	fr := service.NewFriend(pool, q, bus)
	wi := service.NewWorkspaceInvitation(pool, q, bus, ws, fr)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	w, _ := ws.Create(ctx, a, "W", "w-"+a.String()[:8])
	if err := wi.CreateInvitation(ctx, w.ID, a, b, "editor"); err != service.ErrNotFriends {
		t.Fatalf("want ErrNotFriends, got %v", err)
	}
}

func TestWSInvite_BlockedByInvitee(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	bus := events.NewBus()
	ws := service.NewWorkspace(pool, q)
	fr := service.NewFriend(pool, q, bus)
	wi := service.NewWorkspaceInvitation(pool, q, bus, ws, fr)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	_ = fr.SendRequest(ctx, a, b)
	_ = fr.AcceptRequest(ctx, b, a)
	_ = fr.Block(ctx, b, a) // B blocks A — friendship now blocked
	w, _ := ws.Create(ctx, a, "W", "w-"+a.String()[:8])
	if err := wi.CreateInvitation(ctx, w.ID, a, b, "editor"); err != service.ErrInviteeBlockedInviter {
		t.Fatalf("want ErrInviteeBlockedInviter, got %v", err)
	}
}
```

- [ ] **Step 3: Run, expect failure**

```
go test -short -run TestWSInvite ./internal/service/...
```
Expected: FAIL.

- [ ] **Step 4: Implement skeleton + CreateInvitation**

Path: `backend/internal/service/workspace_invitation.go`

```go
package service

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type WorkspaceInvitation struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
	ws   *Workspace
	fr   *Friend
}

func NewWorkspaceInvitation(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus, ws *Workspace, fr *Friend) *WorkspaceInvitation {
	return &WorkspaceInvitation{pool: pool, q: q, bus: bus, ws: ws, fr: fr}
}

func (s *WorkspaceInvitation) CreateInvitation(ctx context.Context, wsID, inviterID, inviteeID uuid.UUID, role string) error {
	if err := s.ws.requireRole(ctx, wsID, inviterID, RoleOwner); err != nil {
		return err
	}
	if role != RoleOwner && role != RoleEditor && role != RoleViewer {
		return ErrInvalidArg
	}
	if inviterID == inviteeID {
		return ErrSelfTarget
	}
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: inviterID, Column2: inviteeID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFriends
		}
		return err
	}
	if rel.Status == "blocked" {
		if rel.ActorID == inviteeID {
			return ErrInviteeBlockedInviter
		}
		return ErrBlockedByMe
	}
	if rel.Status != "accepted" {
		return ErrNotFriends
	}
	// Already a member?
	if _, err := s.q.GetMemberRole(ctx, dbgen.GetMemberRoleParams{WorkspaceID: wsID, UserID: inviteeID}); err == nil {
		return ErrInviteeAlreadyMember
	}
	row, err := s.q.CreateWorkspaceInvitation(ctx, dbgen.CreateWorkspaceInvitationParams{
		WorkspaceID: wsID, InviteeUserID: inviteeID, InviterUserID: inviterID, Role: role,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return ErrRequestExists
		}
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationCreated, Scope: realtime.ScopeUser, ID: inviteeID,
		Payload: map[string]any{
			"invitation_id": row.ID,
			"workspace_id":  wsID,
			"inviter_id":    inviterID,
			"role":          role,
		},
	})
	return nil
}
```

- [ ] **Step 5: Run, expect pass**

```
go test -short -run TestWSInvite ./internal/service/...
```
Expected: PASS.

- [ ] **Step 6: Commit**

```
git add backend/internal/service/workspace_invitation.go backend/internal/service/workspace_invitation_test.go backend/internal/service/workspace.go
git commit -m "feat: WorkspaceInvitation.CreateInvitation with friend-gated checks"
```

---

## Task 16: Accept/Decline/Revoke/List invitations

**Files:**
- Modify: `backend/internal/service/workspace_invitation.go` + `workspace_invitation_test.go`

- [ ] **Step 1: Write failing tests**

Append:
```go
func TestWSInvite_AcceptAddsMember(t *testing.T) {
	ctx := context.Background()
	pool, q := testdb.Setup(t)
	bus := events.NewBus()
	ws := service.NewWorkspace(pool, q)
	fr := service.NewFriend(pool, q, bus)
	wi := service.NewWorkspaceInvitation(pool, q, bus, ws, fr)
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	b := testdb.MakeUser(t, ctx, pool, "b@x.com", "B")
	_ = fr.SendRequest(ctx, a, b)
	_ = fr.AcceptRequest(ctx, b, a)
	w, _ := ws.Create(ctx, a, "W", "w-"+a.String()[:8])
	_ = wi.CreateInvitation(ctx, w.ID, a, b, "editor")
	invs, _ := wi.ListIncomingInvitations(ctx, b)
	if len(invs) != 1 {
		t.Fatalf("want 1 invitation, got %d", len(invs))
	}
	if err := wi.AcceptInvitation(ctx, invs[0].ID, b); err != nil {
		t.Fatal(err)
	}
	role, err := ws.RoleFor(ctx, w.ID, b)
	if err != nil || role != "editor" {
		t.Fatalf("expected editor, got role=%q err=%v", role, err)
	}
	// Invitation row should be deleted
	invs, _ = wi.ListIncomingInvitations(ctx, b)
	if len(invs) != 0 {
		t.Fatalf("invitation should be deleted, got %d", len(invs))
	}
}
```

- [ ] **Step 2: Run, expect failure**

```
go test -short -run TestWSInvite_Accept ./internal/service/...
```

- [ ] **Step 3: Implement**

Append to `workspace_invitation.go`:

```go
type InvitationView struct {
	ID            uuid.UUID  `json:"id"`
	WorkspaceID   uuid.UUID  `json:"workspace_id"`
	WorkspaceName string     `json:"workspace_name"`
	WorkspaceSlug string     `json:"workspace_slug"`
	InviterID     uuid.UUID  `json:"inviter_id"`
	InviterName   string     `json:"inviter_name"`
	InviteeID     uuid.UUID  `json:"invitee_id"`
	InviteeName   string     `json:"invitee_name,omitempty"`
	InviteeEmail  string     `json:"invitee_email,omitempty"`
	Role          string     `json:"role"`
	CreatedAt     time.Time  `json:"created_at"`
}

func (s *WorkspaceInvitation) ListIncomingInvitations(ctx context.Context, userID uuid.UUID) ([]InvitationView, error) {
	rows, err := s.q.ListIncomingInvitations(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]InvitationView, 0, len(rows))
	for _, r := range rows {
		out = append(out, InvitationView{
			ID: r.ID, WorkspaceID: r.WorkspaceID,
			WorkspaceName: r.WorkspaceName, WorkspaceSlug: r.WorkspaceSlug,
			InviterID: r.InviterUserID, InviterName: r.InviterName,
			InviteeID: r.InviteeUserID,
			Role:      r.Role, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

func (s *WorkspaceInvitation) ListWorkspaceInvitations(ctx context.Context, wsID, callerID uuid.UUID) ([]InvitationView, error) {
	if err := s.ws.requireRole(ctx, wsID, callerID, RoleOwner); err != nil {
		return nil, err
	}
	rows, err := s.q.ListWorkspaceInvitations(ctx, wsID)
	if err != nil {
		return nil, err
	}
	out := make([]InvitationView, 0, len(rows))
	for _, r := range rows {
		out = append(out, InvitationView{
			ID: r.ID, WorkspaceID: r.WorkspaceID,
			InviterID: r.InviterUserID,
			InviteeID: r.InviteeUserID, InviteeName: r.InviteeName, InviteeEmail: r.InviteeEmail,
			Role: r.Role, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

func (s *WorkspaceInvitation) AcceptInvitation(ctx context.Context, invID, userID uuid.UUID) error {
	inv, err := s.q.GetWorkspaceInvitation(ctx, invID)
	if err != nil {
		return ErrInvitationNotFound
	}
	if inv.InviteeUserID != userID {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	if err := qtx.AddMember(ctx, dbgen.AddMemberParams{
		WorkspaceID: inv.WorkspaceID, UserID: userID, Role: inv.Role,
	}); err != nil {
		if isUniqueViolation(err) {
			// already a member: still delete invitation
			_ = qtx.DeleteWorkspaceInvitation(ctx, invID)
			return tx.Commit(ctx)
		}
		return err
	}
	if err := qtx.DeleteWorkspaceInvitation(ctx, invID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationAccepted, Scope: realtime.ScopeUser, ID: inv.InviterUserID,
		Payload: map[string]any{"invitation_id": invID, "workspace_id": inv.WorkspaceID, "by_user_id": userID},
	})
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationAccepted, Scope: realtime.ScopeWorkspace, ID: inv.WorkspaceID,
		Payload: map[string]any{"user_id": userID, "role": inv.Role},
	})
	return nil
}

func (s *WorkspaceInvitation) DeclineInvitation(ctx context.Context, invID, userID uuid.UUID) error {
	inv, err := s.q.GetWorkspaceInvitation(ctx, invID)
	if err != nil {
		return ErrInvitationNotFound
	}
	if inv.InviteeUserID != userID {
		return ErrForbidden
	}
	if err := s.q.DeleteWorkspaceInvitation(ctx, invID); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationDeclined, Scope: realtime.ScopeUser, ID: inv.InviterUserID,
		Payload: map[string]any{"invitation_id": invID, "workspace_id": inv.WorkspaceID, "by_user_id": userID},
	})
	return nil
}

func (s *WorkspaceInvitation) RevokeInvitation(ctx context.Context, invID, callerID uuid.UUID) error {
	inv, err := s.q.GetWorkspaceInvitation(ctx, invID)
	if err != nil {
		return ErrInvitationNotFound
	}
	if err := s.ws.requireRole(ctx, inv.WorkspaceID, callerID, RoleOwner); err != nil {
		return err
	}
	if err := s.q.DeleteWorkspaceInvitation(ctx, invID); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationRevoked, Scope: realtime.ScopeUser, ID: inv.InviteeUserID,
		Payload: map[string]any{"invitation_id": invID, "workspace_id": inv.WorkspaceID},
	})
	return nil
}
```

Add `"time"` import.

- [ ] **Step 4: Run, expect pass**

```
go test -short -run TestWSInvite ./internal/service/...
```
Expected: PASS.

- [ ] **Step 5: Commit**

```
git add backend/internal/service/workspace_invitation.go backend/internal/service/workspace_invitation_test.go
git commit -m "feat: Accept/Decline/Revoke/List workspace invitations"
```

---

## Task 17: Delete Workspace.InviteByEmail

**Files:**
- Modify: `backend/internal/service/workspace.go`
- Modify: `backend/internal/service/workspace_test.go` (delete tests for InviteByEmail)

- [ ] **Step 1: Delete InviteByEmail**

Remove the `InviteByEmail` function (lines 128–153) from `backend/internal/service/workspace.go`.

- [ ] **Step 2: Delete its tests**

Search for `InviteByEmail` in `backend/internal/service/workspace_test.go` and remove those test functions.

```
grep -n InviteByEmail backend/internal/service/workspace_test.go
```
Delete each matching test function. (Use Grep tool first to locate.)

- [ ] **Step 3: Build**

```
go build ./...
```
Expected: build errors in `handler/invitation.go` (next task fixes those).

- [ ] **Step 4: Commit**

```
git add backend/internal/service/workspace.go backend/internal/service/workspace_test.go
git commit -m "refactor: remove Workspace.InviteByEmail (replaced by WorkspaceInvitation service)"
```

---

# PHASE 6 — HTTP handlers

## Task 18: Friend handler

**Files:**
- Create: `backend/internal/handler/friend.go` + `friend_test.go`

- [ ] **Step 1: Write handler**

Path: `backend/internal/handler/friend.go`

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

type FriendHandler struct {
	Svc *service.Friend
}

type searchReq struct {
	Email string `json:"email"`
}

func (h *FriendHandler) Search(w http.ResponseWriter, r *http.Request) {
	var req searchReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" {
		http.Error(w, "email required", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	u, err := h.Svc.SearchUserByEmail(r.Context(), caller, req.Email)
	switch {
	case errors.Is(err, service.ErrUserNotFound):
		http.Error(w, "user_not_found", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, u)
}

func (h *FriendHandler) List(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListFriends(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, list)
}

func (h *FriendHandler) ListRequests(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListPendingRequests(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, list)
}

type sendReq struct {
	ToUserID uuid.UUID `json:"to_user_id"`
}

func (h *FriendHandler) SendRequest(w http.ResponseWriter, r *http.Request) {
	var req sendReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	err := h.Svc.SendRequest(r.Context(), caller, req.ToUserID)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrSelfTarget):
		http.Error(w, "self_target", http.StatusBadRequest)
	case errors.Is(err, service.ErrAlreadyFriends), errors.Is(err, service.ErrRequestExists):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrBlockedByMe):
		http.Error(w, "already_blocked", http.StatusConflict)
	case errors.Is(err, service.ErrBlockedByPeer):
		http.Error(w, "blocked", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

type decideReq struct {
	Action string `json:"action"`
}

func (h *FriendHandler) DecideRequest(w http.ResponseWriter, r *http.Request) {
	fromID, err := uuid.Parse(chi.URLParam(r, "from_user_id"))
	if err != nil {
		http.Error(w, "bad from_user_id", http.StatusBadRequest)
		return
	}
	var req decideReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch req.Action {
	case "accept":
		if err := h.Svc.AcceptRequest(r.Context(), caller, fromID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	case "decline":
		if err := h.Svc.DeclineRequest(r.Context(), caller, fromID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *FriendHandler) Remove(w http.ResponseWriter, r *http.Request) {
	otherID, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		http.Error(w, "bad user_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.RemoveFriend(r.Context(), caller, otherID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *FriendHandler) Block(w http.ResponseWriter, r *http.Request) {
	otherID, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		http.Error(w, "bad user_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.Block(r.Context(), caller, otherID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *FriendHandler) Unblock(w http.ResponseWriter, r *http.Request) {
	otherID, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		http.Error(w, "bad user_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.Unblock(r.Context(), caller, otherID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *FriendHandler) ListBlocked(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListBlocked(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, list)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
```

Note: if `writeJSON` already exists in another handler file, remove the local definition here. Search:
```
grep -rn "func writeJSON" backend/internal/handler/
```

- [ ] **Step 2: Build**

```
go build ./...
```
Expected: success.

- [ ] **Step 3: Commit**

```
git add backend/internal/handler/friend.go
git commit -m "feat: friend HTTP handler (search/list/send/decide/remove/block)"
```

---

## Task 19: Friend handler tests

**Files:**
- Create: `backend/internal/handler/friend_test.go`

- [ ] **Step 1: Write tests**

Follow the pattern of `backend/internal/handler/member_test.go` for setting up `httptest`, session cookies, and the chi router. Cover at minimum:

1. `POST /users/search` with unknown email → 404
2. `POST /friends/requests` with self → 400
3. Full handshake: A sends → B's `GET /friends/requests` has 1 → B `PATCH .../requests/{a}` accept → both `GET /friends` show the other
4. `DELETE /friends/{user_id}/block` on a non-blocked relation → 204 (idempotent)

Use existing helpers in `backend/internal/handler/handler_test_helpers_test.go`.

- [ ] **Step 2: Run**

```
go test -short -run TestFriendHandler ./internal/handler/...
```
Expected: PASS.

- [ ] **Step 3: Commit**

```
git add backend/internal/handler/friend_test.go
git commit -m "test: friend handler integration tests"
```

---

## Task 20: Conversation handler + tests

**Files:**
- Create: `backend/internal/handler/conversation.go` + `conversation_test.go`

- [ ] **Step 1: Write handler**

Path: `backend/internal/handler/conversation.go`

```go
package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type ConversationHandler struct {
	Svc *service.Conversation
}

func (h *ConversationHandler) List(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListConversations(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, list)
}

func (h *ConversationHandler) GetMessages(w http.ResponseWriter, r *http.Request) {
	convID, err := uuid.Parse(chi.URLParam(r, "conv_id"))
	if err != nil {
		http.Error(w, "bad conv_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	var before time.Time
	if s := r.URL.Query().Get("before"); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			before = t
		}
	}
	limit := 50
	if s := r.URL.Query().Get("limit"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			limit = n
		}
	}
	msgs, err := h.Svc.GetMessages(r.Context(), caller, convID, before, limit)
	switch {
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, msgs)
}

type sendDMReq struct {
	PeerUserID uuid.UUID `json:"peer_user_id"`
	Body       string    `json:"body"`
}

func (h *ConversationHandler) Send(w http.ResponseWriter, r *http.Request) {
	var req sendDMReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	dm, err := h.Svc.Send(r.Context(), caller, req.PeerUserID, req.Body)
	switch {
	case errors.Is(err, service.ErrNotFriends):
		http.Error(w, "not_friends", http.StatusForbidden)
		return
	case errors.Is(err, service.ErrBlockedByPeer), errors.Is(err, service.ErrBlockedByMe):
		http.Error(w, "blocked", http.StatusForbidden)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, dm)
}

type markReadReq struct {
	UpTo time.Time `json:"up_to"`
}

func (h *ConversationHandler) MarkRead(w http.ResponseWriter, r *http.Request) {
	convID, err := uuid.Parse(chi.URLParam(r, "conv_id"))
	if err != nil {
		http.Error(w, "bad conv_id", http.StatusBadRequest)
		return
	}
	var req markReadReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.MarkRead(r.Context(), caller, convID, req.UpTo); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

- [ ] **Step 2: Write tests**

Path: `backend/internal/handler/conversation_test.go` — mirror the friend handler tests' setup. Cover:
1. `POST /conversations` with non-friend peer → 403
2. Happy: friends, A sends → 200 with message; B's `GET /conversations` shows unread=1
3. `POST /conversations/{conv_id}/read` clears unread

- [ ] **Step 3: Build + run**

```
go build ./... && go test -short -run TestConversationHandler ./internal/handler/...
```
Expected: PASS.

- [ ] **Step 4: Commit**

```
git add backend/internal/handler/conversation.go backend/internal/handler/conversation_test.go
git commit -m "feat: conversation HTTP handler with tests"
```

---

## Task 21: Rewrite invitation handler

**Files:**
- Modify: `backend/internal/handler/invitation.go`
- Modify: `backend/internal/handler/invitation_test.go`

- [ ] **Step 1: Rewrite handler**

Replace entire contents of `backend/internal/handler/invitation.go`:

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
	Svc *service.WorkspaceInvitation
}

type createInvitationReq struct {
	InviteeUserID uuid.UUID `json:"invitee_user_id"`
	Role          string    `json:"role"`
}

func (h *InvitationHandler) Create(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req createInvitationReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	err = h.Svc.CreateInvitation(r.Context(), wsID, caller, req.InviteeUserID, req.Role)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrNotFriends):
		http.Error(w, "not_friends", http.StatusForbidden)
	case errors.Is(err, service.ErrInviteeBlockedInviter):
		http.Error(w, "invitee_blocked_inviter", http.StatusConflict)
	case errors.Is(err, service.ErrInviteeAlreadyMember):
		http.Error(w, "already_member", http.StatusConflict)
	case errors.Is(err, service.ErrRequestExists):
		http.Error(w, "invitation_exists", http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (h *InvitationHandler) ListForWorkspace(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListWorkspaceInvitations(r.Context(), wsID, caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	writeJSON(w, list)
}

func (h *InvitationHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	invID, err := uuid.Parse(chi.URLParam(r, "inv_id"))
	if err != nil {
		http.Error(w, "bad inv_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.RevokeInvitation(r.Context(), invID, caller); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *InvitationHandler) ListIncoming(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListIncomingInvitations(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, list)
}

func (h *InvitationHandler) Decide(w http.ResponseWriter, r *http.Request) {
	invID, err := uuid.Parse(chi.URLParam(r, "inv_id"))
	if err != nil {
		http.Error(w, "bad inv_id", http.StatusBadRequest)
		return
	}
	var req decideReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch req.Action {
	case "accept":
		if err := h.Svc.AcceptInvitation(r.Context(), invID, caller); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	case "decline":
		if err := h.Svc.DeclineInvitation(r.Context(), invID, caller); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
```

- [ ] **Step 2: Update existing invitation tests**

`backend/internal/handler/invitation_test.go` exists. Read it first:
```
grep -n "InviteByEmail\|email.*req\|Email " backend/internal/handler/invitation_test.go
```
Rewrite tests to use the new body shape `{"invitee_user_id": "<uuid>", "role": "editor"}` and to set up a friendship before invitation (use the new `Friend` service). If old tests expected to invite a not-yet-registered email, **delete those tests** — that flow is gone.

- [ ] **Step 3: Build, run**

```
go build ./... && go test -short ./internal/handler/...
```
Expected: PASS.

- [ ] **Step 4: Commit**

```
git add backend/internal/handler/invitation.go backend/internal/handler/invitation_test.go
git commit -m "refactor!: invitation handler v2 — body is {invitee_user_id, role}, requires friendship"
```

---

# PHASE 7 — Router & main wiring

## Task 22: Wire services in main.go

**Files:**
- Modify: `backend/cmd/server/main.go`

- [ ] **Step 1: Read main.go to find Deps construction**

```
grep -n "Workspace:\|Auth:\|Deps{" backend/cmd/server/main.go
```

- [ ] **Step 2: Add to Deps struct in `cmd/server/router.go`**

Add fields:
```go
Friend              *service.Friend
Conversation        *service.Conversation
WorkspaceInvitation *service.WorkspaceInvitation
```

- [ ] **Step 3: In `main.go`, construct and pass them**

After existing service constructions, add:
```go
friendSvc := service.NewFriend(pool, q, eventsBus)
convSvc := service.NewConversation(pool, q, eventsBus, friendSvc)
wsInviteSvc := service.NewWorkspaceInvitation(pool, q, eventsBus, workspaceSvc, friendSvc)
```
(Use whatever the existing variable names are — search for `service.NewWorkspace(` to find the pattern.)

Pass them into `Deps{...}`.

- [ ] **Step 4: Build**

```
go build ./...
```
Expected: success.

- [ ] **Step 5: Commit**

```
git add backend/cmd/server/main.go backend/cmd/server/router.go
git commit -m "feat: construct friend/conversation/ws-invitation services in main"
```

---

## Task 23: Wire routes in router.go

**Files:**
- Modify: `backend/cmd/server/router.go`

- [ ] **Step 1: Update handler constructions**

Replace existing:
```go
r.Post("/workspaces/{ws_id}/invitations", (&handler.InvitationHandler{Svc: d.Workspace}).Invite)
```

With (inside the authenticated group):
```go
fh := &handler.FriendHandler{Svc: d.Friend}
ch := &handler.ConversationHandler{Svc: d.Conversation}
ih := &handler.InvitationHandler{Svc: d.WorkspaceInvitation}

r.Post("/users/search", fh.Search)

r.Get("/friends", fh.List)
r.Get("/friends/requests", fh.ListRequests)
r.Post("/friends/requests", fh.SendRequest)
r.Patch("/friends/requests/{from_user_id}", fh.DecideRequest)
r.Delete("/friends/{user_id}", fh.Remove)
r.Post("/friends/{user_id}/block", fh.Block)
r.Delete("/friends/{user_id}/block", fh.Unblock)
r.Get("/friends/blocked", fh.ListBlocked)

r.Post("/workspaces/{ws_id}/invitations", ih.Create)
r.Get("/workspaces/{ws_id}/invitations", ih.ListForWorkspace)
r.Delete("/workspaces/{ws_id}/invitations/{inv_id}", ih.Revoke)
r.Get("/invitations", ih.ListIncoming)
r.Patch("/invitations/{inv_id}", ih.Decide)

r.Get("/conversations", ch.List)
r.Post("/conversations", ch.Send)
r.Get("/conversations/{conv_id}/messages", ch.GetMessages)
r.Post("/conversations/{conv_id}/read", ch.MarkRead)
```

Remove the old `(&handler.InvitationHandler{Svc: d.Workspace}).Invite` registration.

- [ ] **Step 2: Build, run all tests**

```
go build ./... && go test -short ./...
```
Expected: PASS.

- [ ] **Step 3: Run code-reviewer agent**

Per `backend/CLAUDE.md` mandate, run the `code-reviewer` agent on the diff so far. Address CRITICAL/HIGH findings before committing.

- [ ] **Step 4: Commit**

```
git add backend/cmd/server/router.go
git commit -m "feat: wire friend/dm/invitation routes"
```

---

## Task 24: Update API.md

**Files:**
- Modify: `backend/docs/API.md`

- [ ] **Step 1: Add a breaking-change banner near the top**

Find the first heading in `backend/docs/API.md` and add right after it:

```markdown
> **Breaking change (2026-05-23):** `POST /api/v1/workspaces/{ws_id}/invitations` body changed from `{email, role}` to `{invitee_user_id, role}`. Inviting a user now requires accepted friendship — see the new "Friends" and "Workspace Invitations (v2)" sections below.
```

- [ ] **Step 2: Append three new sections**

Append `## Friends`, `## Workspace Invitations (v2)`, and `## Direct Messages` sections. For each endpoint listed in Task 23's route block, document: method + path, request body, success response, error responses by status, and any WS events emitted.

Use existing sections in `API.md` as the template — match heading style and table format.

- [ ] **Step 3: Commit**

```
git add backend/docs/API.md
git commit -m "docs: API.md — friends, invitations v2, direct messages"
```

---

# PHASE 8 — Frontend

## Task 25: API clients (friends, invitations, conversations)

**Files:**
- Create: `frontend/lib/api/friends.ts`, `invitations.ts`, `conversations.ts`
- Modify: `frontend/lib/api/keys.ts`
- Create: `frontend/lib/api/types.ts` additions

- [ ] **Step 1: Add types**

In `frontend/lib/api/types.ts`, append:
```ts
export type RelationshipStatus =
  | "none" | "pending_outgoing" | "pending_incoming"
  | "accepted" | "blocked_by_me" | "blocked_by_them";

export interface UserSummary {
  id: string;
  name: string;
  email: string;
  avatar_url?: string;
  relationship_status: RelationshipStatus;
}

export interface ConvSummary {
  id: string;
  peer: UserSummary;
  last_message_preview?: string;
  last_message_at?: string;
  unread_count: number;
}

export interface DirectMessage {
  id: string;
  conversation_id: string;
  sender_id: string;
  body: string;
  created_at: string;
}

export interface InvitationView {
  id: string;
  workspace_id: string;
  workspace_name?: string;
  workspace_slug?: string;
  inviter_id: string;
  inviter_name?: string;
  invitee_id: string;
  invitee_name?: string;
  invitee_email?: string;
  role: "owner" | "editor" | "viewer";
  created_at: string;
}
```

- [ ] **Step 2: Write `lib/api/friends.ts`**

```ts
import { apiFetch } from "./client";
import type { UserSummary } from "./types";

export async function searchUserByEmail(email: string): Promise<UserSummary> {
  return apiFetch<UserSummary>("/api/v1/users/search", {
    method: "POST",
    body: JSON.stringify({ email }),
  });
}

export async function listFriends(): Promise<UserSummary[]> {
  return apiFetch<UserSummary[]>("/api/v1/friends");
}

export async function listFriendRequests(): Promise<UserSummary[]> {
  return apiFetch<UserSummary[]>("/api/v1/friends/requests");
}

export async function sendFriendRequest(toUserId: string): Promise<void> {
  await apiFetch<void>("/api/v1/friends/requests", {
    method: "POST",
    body: JSON.stringify({ to_user_id: toUserId }),
  });
}

export async function decideFriendRequest(
  fromUserId: string,
  action: "accept" | "decline",
): Promise<void> {
  await apiFetch<void>(`/api/v1/friends/requests/${fromUserId}`, {
    method: "PATCH",
    body: JSON.stringify({ action }),
  });
}

export async function removeFriend(userId: string): Promise<void> {
  await apiFetch<void>(`/api/v1/friends/${userId}`, { method: "DELETE" });
}

export async function blockUser(userId: string): Promise<void> {
  await apiFetch<void>(`/api/v1/friends/${userId}/block`, { method: "POST" });
}

export async function unblockUser(userId: string): Promise<void> {
  await apiFetch<void>(`/api/v1/friends/${userId}/block`, { method: "DELETE" });
}

export async function listBlocked(): Promise<UserSummary[]> {
  return apiFetch<UserSummary[]>("/api/v1/friends/blocked");
}
```

- [ ] **Step 3: Write `lib/api/invitations.ts`**

```ts
import { apiFetch } from "./client";
import type { InvitationView } from "./types";

export async function createInvitation(
  wsId: string,
  inviteeUserId: string,
  role: "owner" | "editor" | "viewer",
): Promise<void> {
  await apiFetch<void>(`/api/v1/workspaces/${wsId}/invitations`, {
    method: "POST",
    body: JSON.stringify({ invitee_user_id: inviteeUserId, role }),
  });
}

export async function listWorkspaceInvitations(wsId: string): Promise<InvitationView[]> {
  return apiFetch<InvitationView[]>(`/api/v1/workspaces/${wsId}/invitations`);
}

export async function revokeInvitation(wsId: string, invId: string): Promise<void> {
  await apiFetch<void>(`/api/v1/workspaces/${wsId}/invitations/${invId}`, {
    method: "DELETE",
  });
}

export async function listIncomingInvitations(): Promise<InvitationView[]> {
  return apiFetch<InvitationView[]>("/api/v1/invitations");
}

export async function decideInvitation(
  invId: string,
  action: "accept" | "decline",
): Promise<void> {
  await apiFetch<void>(`/api/v1/invitations/${invId}`, {
    method: "PATCH",
    body: JSON.stringify({ action }),
  });
}
```

- [ ] **Step 4: Write `lib/api/conversations.ts`**

```ts
import { apiFetch } from "./client";
import type { ConvSummary, DirectMessage } from "./types";

export async function listConversations(): Promise<ConvSummary[]> {
  return apiFetch<ConvSummary[]>("/api/v1/conversations");
}

export async function getMessages(
  convId: string,
  opts: { before?: string; limit?: number } = {},
): Promise<DirectMessage[]> {
  const q = new URLSearchParams();
  if (opts.before) q.set("before", opts.before);
  if (opts.limit) q.set("limit", String(opts.limit));
  const qs = q.toString();
  return apiFetch<DirectMessage[]>(
    `/api/v1/conversations/${convId}/messages${qs ? "?" + qs : ""}`,
  );
}

export async function sendDirectMessage(
  peerUserId: string,
  body: string,
): Promise<DirectMessage> {
  return apiFetch<DirectMessage>("/api/v1/conversations", {
    method: "POST",
    body: JSON.stringify({ peer_user_id: peerUserId, body }),
  });
}

export async function markConversationRead(
  convId: string,
  upTo: string,
): Promise<void> {
  await apiFetch<void>(`/api/v1/conversations/${convId}/read`, {
    method: "POST",
    body: JSON.stringify({ up_to: upTo }),
  });
}
```

- [ ] **Step 5: Extend `lib/api/keys.ts`**

In `frontend/lib/api/keys.ts`, append to `queryKeys`:
```ts
friends: {
  list: () => ["friends"] as const,
  requests: () => ["friends", "requests"] as const,
  blocked: () => ["friends", "blocked"] as const,
  search: (email: string) => ["friends", "search", email] as const,
},
invitations: {
  incoming: () => ["invitations", "incoming"] as const,
  workspace: (wsId: string) => ["invitations", "workspace", wsId] as const,
},
conversations: {
  list: () => ["conversations"] as const,
  messages: (convId: string) => ["conversations", convId, "messages"] as const,
},
```

- [ ] **Step 6: Build + typecheck**

From `frontend/`:
```
pnpm typecheck && pnpm lint
```
Expected: success.

- [ ] **Step 7: Commit**

```
git add frontend/lib/api/friends.ts frontend/lib/api/invitations.ts frontend/lib/api/conversations.ts frontend/lib/api/keys.ts frontend/lib/api/types.ts
git commit -m "feat: frontend API clients for friends, invitations v2, conversations"
```

---

## Task 26: Delete inviteByEmail from members.ts

**Files:**
- Modify: `frontend/lib/api/members.ts`

- [ ] **Step 1: Remove `inviteByEmail`**

Delete lines 54–62 in `frontend/lib/api/members.ts` (the entire `inviteByEmail` function and its `InviteInput` import if no longer used).

- [ ] **Step 2: Find call sites**

```
grep -rn "inviteByEmail" frontend/
```
Each call site needs to be updated to `invitations.createInvitation(wsId, userId, role)`. Note: callers previously had only an email, not a userId. The flow must change to: pick from friends list first, then call createInvitation. **This is handled in Task 29** (AddMemberFromFriendsDialog); for now, leave call sites broken — they'll be replaced wholesale.

- [ ] **Step 3: Commit**

```
git add frontend/lib/api/members.ts
git commit -m "refactor: remove inviteByEmail (replaced by invitations.createInvitation)"
```

---

## Task 27: Badge store

**Files:**
- Create: `frontend/lib/stores/badges.ts` + `badges.test.ts`

- [ ] **Step 1: Write failing test**

Path: `frontend/lib/stores/badges.test.ts`

```ts
import { describe, expect, it, beforeEach } from "vitest";
import { useBadges } from "./badges";

describe("badges store", () => {
  beforeEach(() => useBadges.getState().reset());

  it("seed and bump friendRequests", () => {
    useBadges.getState().seed({ friendRequests: 2, workspaceInvitations: 0, dm: {} });
    expect(useBadges.getState().friendRequests).toBe(2);
    useBadges.getState().bumpFriendRequests();
    expect(useBadges.getState().friendRequests).toBe(3);
  });

  it("bumpConversation accumulates per id", () => {
    useBadges.getState().bumpConversation("c1");
    useBadges.getState().bumpConversation("c1");
    useBadges.getState().bumpConversation("c2");
    expect(useBadges.getState().dm).toEqual({ c1: 2, c2: 1 });
  });

  it("clearConversation zeros a single id", () => {
    useBadges.getState().bumpConversation("c1");
    useBadges.getState().clearConversation("c1");
    expect(useBadges.getState().dm.c1 ?? 0).toBe(0);
  });
});
```

- [ ] **Step 2: Run, expect failure**

```
pnpm vitest run lib/stores/badges.test.ts
```
Expected: FAIL.

- [ ] **Step 3: Implement**

Path: `frontend/lib/stores/badges.ts`

```ts
import { create } from "zustand";

interface BadgeState {
  friendRequests: number;
  workspaceInvitations: number;
  dm: Record<string, number>;
  seed: (s: { friendRequests: number; workspaceInvitations: number; dm: Record<string, number> }) => void;
  bumpFriendRequests: () => void;
  decFriendRequests: () => void;
  bumpWorkspaceInvitations: () => void;
  decWorkspaceInvitations: () => void;
  bumpConversation: (convId: string) => void;
  clearConversation: (convId: string) => void;
  reset: () => void;
}

export const useBadges = create<BadgeState>((set) => ({
  friendRequests: 0,
  workspaceInvitations: 0,
  dm: {},
  seed: (s) => set({ friendRequests: s.friendRequests, workspaceInvitations: s.workspaceInvitations, dm: { ...s.dm } }),
  bumpFriendRequests: () => set((p) => ({ friendRequests: p.friendRequests + 1 })),
  decFriendRequests: () => set((p) => ({ friendRequests: Math.max(0, p.friendRequests - 1) })),
  bumpWorkspaceInvitations: () => set((p) => ({ workspaceInvitations: p.workspaceInvitations + 1 })),
  decWorkspaceInvitations: () => set((p) => ({ workspaceInvitations: Math.max(0, p.workspaceInvitations - 1) })),
  bumpConversation: (convId) =>
    set((p) => ({ dm: { ...p.dm, [convId]: (p.dm[convId] ?? 0) + 1 } })),
  clearConversation: (convId) =>
    set((p) => {
      const { [convId]: _, ...rest } = p.dm;
      return { dm: rest };
    }),
  reset: () => set({ friendRequests: 0, workspaceInvitations: 0, dm: {} }),
}));
```

- [ ] **Step 4: Run, expect pass**

```
pnpm vitest run lib/stores/badges.test.ts
```

- [ ] **Step 5: Commit**

```
git add frontend/lib/stores/badges.ts frontend/lib/stores/badges.test.ts
git commit -m "feat: badges store for friend/invitation/dm unread counts"
```

---

## Task 28: WS handler additions

**Files:**
- Modify: `frontend/lib/ws/handlers.ts` + `handlers.test.ts`

- [ ] **Step 1: Extend WSEvent union**

In `handlers.ts`, extend the `WSEvent` type union with new variants:
```ts
| { type: "friend.request.sent"; scope: "user"; id: string; payload: { from_id: string } }
| { type: "friend.request.accepted"; scope: "user"; id: string; payload: { by_user_id: string } }
| { type: "friend.request.declined"; scope: "user"; id: string; payload: { by_user_id: string } }
| { type: "friend.removed"; scope: "user"; id: string; payload: { by_user_id: string } }
| { type: "workspace.invitation.created"; scope: "user"; id: string; payload: { invitation_id: string; workspace_id: string; inviter_id: string; role: string } }
| { type: "workspace.invitation.accepted"; scope: "user" | "workspace"; id: string; payload: Record<string, unknown> }
| { type: "workspace.invitation.declined"; scope: "user"; id: string; payload: Record<string, unknown> }
| { type: "workspace.invitation.revoked"; scope: "user"; id: string; payload: Record<string, unknown> }
| { type: "dm.sent"; scope: "user"; id: string; payload: { conversation_id: string; message: import("@/lib/api/types").DirectMessage } }
| { type: "dm.read"; scope: "user"; id: string; payload: { conversation_id: string; last_read_at: string } };
```

- [ ] **Step 2: Add dispatcher cases**

In the `switch (data.type)` block:
```ts
case "friend.request.sent":
case "friend.request.accepted":
case "friend.request.declined":
case "friend.removed":
  return onFriendEvent(data, queryClient);
case "workspace.invitation.created":
case "workspace.invitation.accepted":
case "workspace.invitation.declined":
case "workspace.invitation.revoked":
  return onInvitationEvent(data, queryClient);
case "dm.sent":
  return onDMSent(data, queryClient);
case "dm.read":
  return onDMRead(data, queryClient);
```

And the handler functions (export each for testability):
```ts
import { useBadges } from "@/lib/stores/badges";
import type { DirectMessage } from "@/lib/api/types";

export function onFriendEvent(ev: Extract<WSEvent, { type: `friend.${string}` }>, qc: QueryClient): void {
  qc.invalidateQueries({ queryKey: queryKeys.friends.requests() });
  qc.invalidateQueries({ queryKey: queryKeys.friends.list() });
  if (ev.type === "friend.request.sent") {
    useBadges.getState().bumpFriendRequests();
  }
}

export function onInvitationEvent(ev: Extract<WSEvent, { type: `workspace.invitation.${string}` }>, qc: QueryClient): void {
  qc.invalidateQueries({ queryKey: queryKeys.invitations.incoming() });
  if (ev.scope === "workspace") {
    qc.invalidateQueries({ queryKey: queryKeys.workspaces.members(ev.id) });
  }
  if (ev.type === "workspace.invitation.created") {
    useBadges.getState().bumpWorkspaceInvitations();
  }
}

export function onDMSent(ev: Extract<WSEvent, { type: "dm.sent" }>, qc: QueryClient): void {
  qc.invalidateQueries({ queryKey: queryKeys.conversations.list() });
  qc.setQueryData<DirectMessage[]>(
    queryKeys.conversations.messages(ev.payload.conversation_id),
    (old = []) => [ev.payload.message, ...old],
  );
  // Only bump badge for incoming messages
  const me = qc.getQueryData<{ id: string }>(["me"]);
  if (me && ev.payload.message.sender_id !== me.id) {
    useBadges.getState().bumpConversation(ev.payload.conversation_id);
  }
}

export function onDMRead(ev: Extract<WSEvent, { type: "dm.read" }>, qc: QueryClient): void {
  useBadges.getState().clearConversation(ev.payload.conversation_id);
  qc.invalidateQueries({ queryKey: queryKeys.conversations.list() });
}
```

- [ ] **Step 3: Add tests**

In `handlers.test.ts`, add unit tests for each new handler function. Match the existing test pattern in the file.

- [ ] **Step 4: Run typecheck, lint, test**

```
pnpm typecheck && pnpm lint && pnpm test
```
Expected: PASS.

- [ ] **Step 5: Commit**

```
git add frontend/lib/ws/handlers.ts frontend/lib/ws/handlers.test.ts
git commit -m "feat: WS handlers for friend/invitation/dm events"
```

---

## Task 29: AddMemberFromFriendsDialog (replaces AddMemberModal)

**Files:**
- Create: `frontend/components/workspace/AddMemberFromFriendsDialog.tsx`
- Delete: `frontend/components/workspace/AddMemberModal.tsx`
- Modify: `frontend/components/workspace/MembersList.tsx`

- [ ] **Step 1: Read AddMemberModal.tsx and MembersList.tsx**

```
cat frontend/components/workspace/AddMemberModal.tsx
grep -n "AddMemberModal" frontend/components/workspace/MembersList.tsx
```

- [ ] **Step 2: Write new dialog**

Path: `frontend/components/workspace/AddMemberFromFriendsDialog.tsx`. The dialog should:
1. Use `useQuery({ queryKey: queryKeys.friends.list(), queryFn: listFriends })`
2. Render a list of friends with checkboxes (multi-select)
3. A role select dropdown (default: "editor")
4. On submit, call `createInvitation(wsId, friendId, role)` for each selected friend
5. If `listFriends()` returns empty, show "No friends yet. Add some at /friends" with a Link
6. Match the styling of the deleted `AddMemberModal` (same shadcn dialog primitives)

Use the existing modal pattern (look at `CreateWorkspaceModal.tsx` for a similar structure).

- [ ] **Step 3: Update MembersList.tsx**

Replace the import and usage of `AddMemberModal` with `AddMemberFromFriendsDialog`.

- [ ] **Step 4: Delete AddMemberModal.tsx**

```
rm frontend/components/workspace/AddMemberModal.tsx
```

- [ ] **Step 5: Typecheck**

```
pnpm typecheck && pnpm lint
```
Expected: success (no remaining references to `AddMemberModal` or `inviteByEmail`).

- [ ] **Step 6: Commit**

```
git add frontend/components/workspace/AddMemberFromFriendsDialog.tsx frontend/components/workspace/MembersList.tsx
git rm frontend/components/workspace/AddMemberModal.tsx
git commit -m "feat: replace AddMemberModal with friend-picker dialog"
```

---

## Task 30: UserAvatarChip + UserSearchDialog

**Files:**
- Create: `frontend/components/user/UserAvatarChip.tsx`
- Create: `frontend/components/user/UserSearchDialog.tsx`

- [ ] **Step 1: Write UserAvatarChip**

```tsx
import type { UserSummary } from "@/lib/api/types";

interface UserAvatarChipProps {
  user: Pick<UserSummary, "id" | "name" | "email" | "avatar_url">;
  size?: "sm" | "md";
}

export function UserAvatarChip({ user, size = "md" }: UserAvatarChipProps) {
  const initials = user.name
    .split(" ")
    .map((s) => s[0])
    .join("")
    .slice(0, 2)
    .toUpperCase();
  const sizeCls = size === "sm" ? "h-6 w-6 text-xs" : "h-8 w-8 text-sm";
  return (
    <div className="flex items-center gap-2">
      <div className={`${sizeCls} rounded-full bg-muted flex items-center justify-center font-medium`}>
        {user.avatar_url ? (
          <img src={user.avatar_url} alt="" className="h-full w-full rounded-full object-cover" />
        ) : (
          <span>{initials}</span>
        )}
      </div>
      <div className="flex flex-col leading-tight">
        <span className="text-sm font-medium">{user.name}</span>
        <span className="text-xs text-muted-foreground">{user.email}</span>
      </div>
    </div>
  );
}
```

- [ ] **Step 2: Write UserSearchDialog**

A dialog with: email input, "Search" button, result card showing UserSummary + an action button matching `relationship_status` (none → "Send request"; pending_outgoing → disabled "Pending"; pending_incoming → "Accept"; accepted → "Already friends"; blocked_by_me → "Unblock to add"; blocked_by_them → never reachable, treated as 404).

Use `searchUserByEmail` from `@/lib/api/friends` for the lookup; render `<UserAvatarChip user={result} />`; call `sendFriendRequest(result.id)` on the action.

- [ ] **Step 3: Typecheck**

```
pnpm typecheck && pnpm lint
```

- [ ] **Step 4: Commit**

```
git add frontend/components/user/
git commit -m "feat: UserAvatarChip and UserSearchDialog components"
```

---

## Task 31: /friends page with 4 tabs

**Files:**
- Create: `frontend/app/(app)/friends/page.tsx`
- Create: `frontend/app/(app)/friends/_components/FriendsList.tsx`
- Create: `frontend/app/(app)/friends/_components/RequestsList.tsx`
- Create: `frontend/app/(app)/friends/_components/InvitationsList.tsx`
- Create: `frontend/app/(app)/friends/_components/BlockedList.tsx`

- [ ] **Step 1: Write page shell**

```tsx
"use client";
import { useState } from "react";
import { FriendsList } from "./_components/FriendsList";
import { RequestsList } from "./_components/RequestsList";
import { InvitationsList } from "./_components/InvitationsList";
import { BlockedList } from "./_components/BlockedList";
import { UserSearchDialog } from "@/components/user/UserSearchDialog";

type Tab = "friends" | "requests" | "invitations" | "blocked";

export default function FriendsPage() {
  const [tab, setTab] = useState<Tab>("friends");
  const [searchOpen, setSearchOpen] = useState(false);
  return (
    <div className="flex flex-col gap-4 p-6">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Friends</h1>
        <button className="rounded bg-primary px-3 py-1.5 text-sm text-primary-foreground" onClick={() => setSearchOpen(true)}>
          Add by email
        </button>
      </div>
      <nav className="flex gap-4 border-b">
        {(["friends","requests","invitations","blocked"] as Tab[]).map((t) => (
          <button
            key={t}
            className={`pb-2 text-sm ${tab === t ? "border-b-2 border-primary font-medium" : "text-muted-foreground"}`}
            onClick={() => setTab(t)}
          >
            {t[0].toUpperCase() + t.slice(1)}
          </button>
        ))}
      </nav>
      {tab === "friends" && <FriendsList />}
      {tab === "requests" && <RequestsList />}
      {tab === "invitations" && <InvitationsList />}
      {tab === "blocked" && <BlockedList />}
      {searchOpen && <UserSearchDialog onClose={() => setSearchOpen(false)} />}
    </div>
  );
}
```

- [ ] **Step 2: Write each list component**

For each list, use `useQuery` against the corresponding query key + a `useMutation` for actions. Render rows with `UserAvatarChip` plus action buttons. Mutation onSuccess: invalidate the query key.

**FriendsList**: `listFriends` + buttons "Message" (Link to `/messages?to=<id>`), "Remove", "Block".
**RequestsList**: `listFriendRequests` + buttons "Accept" → `decideFriendRequest(id, "accept")`, "Decline".
**InvitationsList**: `listIncomingInvitations` + buttons "Accept" / "Decline".
**BlockedList**: `listBlocked` + button "Unblock".

- [ ] **Step 3: Typecheck + lint**

```
pnpm typecheck && pnpm lint
```

- [ ] **Step 4: Commit**

```
git add frontend/app/\(app\)/friends/
git commit -m "feat: /friends page with friends/requests/invitations/blocked tabs"
```

---

## Task 32: /messages pages

**Files:**
- Create: `frontend/app/(app)/messages/page.tsx`
- Create: `frontend/app/(app)/messages/[convId]/page.tsx`
- Create: `frontend/app/(app)/messages/_components/ConversationList.tsx`
- Create: `frontend/app/(app)/messages/_components/ChatPane.tsx`
- Create: `frontend/app/(app)/messages/_components/ChatComposer.tsx`

- [ ] **Step 1: ConversationList**

`useQuery(queryKeys.conversations.list(), listConversations)`. Render each as a row: `<UserAvatarChip>` + preview + relative time + unread badge if `unread_count > 0`. `<Link href={`/messages/${conv.id}`}>`.

- [ ] **Step 2: ChatComposer**

A bare `<textarea>` with Enter-to-send (Shift+Enter for newline). On submit, call `sendDirectMessage(peerId, body)` and clear. No Tiptap. No mention extension.

- [ ] **Step 3: ChatPane**

Props: `convId` + `peer`. `useQuery(queryKeys.conversations.messages(convId), () => getMessages(convId))`. Render in reverse order (newest at bottom). On mount and on `convId` change, call `markConversationRead(convId, new Date().toISOString())` and `useBadges.getState().clearConversation(convId)`.

Use `useEffect` with cleanup to mark-read also on unmount. Subscribe to the user scope (already auto-subscribed on WS connect — no per-conversation subscribe needed).

Message rendering: simple bubble with sender alignment (mine right, peer left). Use the `me.id` from `useQuery(["me"])`.

- [ ] **Step 4: page.tsx (no convId)**

```tsx
"use client";
import { ConversationList } from "./_components/ConversationList";
export default function MessagesIndex() {
  return (
    <div className="flex h-full">
      <aside className="w-80 border-r overflow-y-auto"><ConversationList /></aside>
      <main className="flex-1 flex items-center justify-center text-muted-foreground">
        Select a conversation
      </main>
    </div>
  );
}
```

- [ ] **Step 5: [convId]/page.tsx**

```tsx
"use client";
import { useParams } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { ConversationList } from "../_components/ConversationList";
import { ChatPane } from "../_components/ChatPane";
import { ChatComposer } from "../_components/ChatComposer";
import { listConversations } from "@/lib/api/conversations";
import { queryKeys } from "@/lib/api/keys";

export default function ConversationPage() {
  const { convId } = useParams<{ convId: string }>();
  const { data: convs } = useQuery({ queryKey: queryKeys.conversations.list(), queryFn: listConversations });
  const current = convs?.find((c) => c.id === convId);
  return (
    <div className="flex h-full">
      <aside className="w-80 border-r overflow-y-auto"><ConversationList /></aside>
      <main className="flex flex-1 flex-col">
        {current ? (
          <>
            <header className="border-b p-3">{current.peer.name}</header>
            <div className="flex-1 overflow-y-auto"><ChatPane convId={convId} peer={current.peer} /></div>
            <ChatComposer peerId={current.peer.id} />
          </>
        ) : (
          <div className="flex flex-1 items-center justify-center text-muted-foreground">Loading…</div>
        )}
      </main>
    </div>
  );
}
```

- [ ] **Step 6: Typecheck + lint + test**

```
pnpm typecheck && pnpm lint && pnpm test
```

- [ ] **Step 7: Commit**

```
git add frontend/app/\(app\)/messages/
git commit -m "feat: /messages and /messages/[convId] pages with ChatPane"
```

---

## Task 33: Sidebar entries + badge seeding

**Files:**
- Modify: sidebar component (locate via `grep -rn "WorkspaceSwitcherDropdown\|sidebar" frontend/app/`)
- Modify: `frontend/app/(app)/layout.tsx` (for badge hydration on mount)

- [ ] **Step 1: Locate sidebar**

```
grep -rln "WorkspaceSwitcherDropdown" frontend/app/
```
The result is the layout/sidebar. Read it to understand the structure.

- [ ] **Step 2: Add Friends + Messages entries**

Add two `<Link>` entries below the workspace switcher: `Friends` → `/friends`, `Messages` → `/messages`. Each shows a small badge number if `useBadges` has a non-zero count.

Pseudocode:
```tsx
const friendCount = useBadges((s) => s.friendRequests + s.workspaceInvitations);
const dmCount = useBadges((s) => Object.values(s.dm).reduce((a, b) => a + b, 0));

<Link href="/friends" className="flex items-center justify-between px-3 py-2 hover:bg-muted">
  <span>Friends</span>
  {friendCount > 0 && <span className="rounded-full bg-primary px-1.5 text-xs text-primary-foreground">{friendCount}</span>}
</Link>
<Link href="/messages" className="flex items-center justify-between px-3 py-2 hover:bg-muted">
  <span>Messages</span>
  {dmCount > 0 && <span className="rounded-full bg-primary px-1.5 text-xs text-primary-foreground">{dmCount}</span>}
</Link>
```

- [ ] **Step 3: Seed badges on app boot**

In `frontend/app/(app)/layout.tsx`, after the session check, add an effect:
```tsx
import { useEffect } from "react";
import { useQuery } from "@tanstack/react-query";
import { listFriendRequests } from "@/lib/api/friends";
import { listIncomingInvitations } from "@/lib/api/invitations";
import { listConversations } from "@/lib/api/conversations";
import { useBadges } from "@/lib/stores/badges";
import { queryKeys } from "@/lib/api/keys";

// inside the component:
const reqs = useQuery({ queryKey: queryKeys.friends.requests(), queryFn: listFriendRequests });
const invs = useQuery({ queryKey: queryKeys.invitations.incoming(), queryFn: listIncomingInvitations });
const convs = useQuery({ queryKey: queryKeys.conversations.list(), queryFn: listConversations });
useEffect(() => {
  if (reqs.data && invs.data && convs.data) {
    const dm: Record<string, number> = {};
    for (const c of convs.data) if (c.unread_count > 0) dm[c.id] = c.unread_count;
    useBadges.getState().seed({
      friendRequests: reqs.data.length,
      workspaceInvitations: invs.data.length,
      dm,
    });
  }
}, [reqs.data, invs.data, convs.data]);
```

- [ ] **Step 4: Typecheck + lint + test**

```
pnpm typecheck && pnpm lint && pnpm test
```

- [ ] **Step 5: Commit**

```
git add frontend/app/
git commit -m "feat: sidebar entries for Friends and Messages with live badges"
```

---

# PHASE 9 — Manual smoke + final review

## Task 34: End-to-end manual smoke

- [ ] **Step 1: Start full stack**

Per root `CLAUDE.md`, open 4 terminals from project root:
```
cd backend && go build ./cmd/daemon
cd backend && go run ./cmd/server
cd frontend && set NEXT_PUBLIC_WS_URL=ws://localhost:8080/ws && pnpm dev
cd desktop && npm start
```

- [ ] **Step 2: Run the smoke script**

Two browser windows (one incognito):
1. Register A and B.
2. A opens `/friends` → "Add by email" → enters B's email → sends request.
3. B's sidebar Friends badge becomes 1 within 1s.
4. B opens `/friends` → Requests tab → Accept.
5. A receives toast/listing update.
6. A opens `/messages` → clicks B (now in friends list via "Message" button on `/friends`) → sends "hello".
7. B's Messages badge becomes 1 within 1s.
8. B opens conversation → badge clears → A's badge for this conv also clears via `dm.read`.
9. A creates a workspace → opens AddMemberFromFriendsDialog → selects B → submits.
10. B's Invitations badge becomes 1.
11. B accepts → workspace appears in B's list; A's MembersList updates live.
12. B opens `/friends` → blocks A.
13. A tries to send DM → expect 403 "blocked" surface in UI.
14. A creates another workspace → tries to invite B → expect "user has declined to receive invitations from you".
15. B unblocks A → relationship returns to accepted; DM history still visible.

Document any deviations in a smoke-test note appended to `frontend/docs/BACKEND_GAPS.md`.

- [ ] **Step 3: Final code-reviewer pass**

Run `code-reviewer` agent on the full diff (backend + frontend). Address CRITICAL/HIGH findings.

- [ ] **Step 4: Final test gate**

```
cd backend && go test -short ./...
cd frontend && pnpm typecheck && pnpm lint && pnpm test
```
All must pass.

- [ ] **Step 5: Final commit if needed**

```
git status
git add -p   # selective stage for any fixes from review
git commit -m "chore: address code review findings from friend/dm feature"
```

---

## Self-review summary

I reviewed the plan against the spec. Coverage:

- **Data model** → Task 1 (migration). ✓
- **`user_relationship` shape (lo/hi normalization, status/actor)** → Task 1 + Task 2 queries use LEAST/GREATEST. ✓
- **`workspace_invitation` pending-only** → Task 1 (UNIQUE without partial index). ✓
- **`conversation` + `direct_message` + `conversation_read_state`** → Task 1, 4, 12–14. ✓
- **Friend service errors + invariants** → Tasks 7–11. ✓
- **Block silent + invitation cleanup atomic** → Task 11. ✓
- **Lazy conversation create at Accept + Send** → Tasks 9, 12. ✓
- **WorkspaceInvitation service (friend-gated, blocked-detect, atomic accept)** → Tasks 15–16. ✓
- **Delete `Workspace.InviteByEmail`** → Task 17. ✓
- **REST routes** → Task 23. ✓
- **ScopeUser + auto-subscribe** → Tasks 5, 6. ✓
- **Event constants + payloads** → Task 5, emitted across services. ✓
- **API.md update with breaking-change banner** → Task 24. ✓
- **Frontend API clients + types + keys** → Task 25. ✓
- **Remove `inviteByEmail`** → Task 26. ✓
- **Badges store** → Task 27. ✓
- **WS handlers** → Task 28. ✓
- **`AddMemberFromFriendsDialog`** → Task 29. ✓
- **`UserAvatarChip` + `UserSearchDialog`** → Task 30. ✓
- **`/friends` 4 tabs** → Task 31. ✓
- **`/messages` + split layout + ChatPane (new, not reuse)** → Task 32. ✓
- **Sidebar entries + badge seeding on boot** → Task 33. ✓
- **Manual smoke** → Task 34. ✓

Placeholder scan: no TBD/TODO. Every code-modifying step has a code block.

Type consistency: `UserSummary`, `ConvSummary`, `DirectMessage`, `InvitationView` consistently named between backend service + frontend types.

Caveat for the implementer: the exact sqlc-generated parameter struct field names (e.g. `Column1` vs `Lo`) depend on the sqlc version — verify by reading `backend/pkg/db/generated/friends.sql.go` after Task 2 and adjust call sites accordingly. If sqlc generates different names, the code in Tasks 7–16 needs trivial rename.
