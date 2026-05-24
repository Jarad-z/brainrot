//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestFriend_SearchByEmail_NotFound(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	fr := service.NewFriend(pool, q, events.NewBus())
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	_, err := fr.SearchUserByEmail(ctx, a, "nobody@x.com")
	if err != service.ErrUserNotFound {
		t.Fatalf("want ErrUserNotFound, got %v", err)
	}
}

func TestFriend_SearchByEmail_BlockedByThemReturnsNotFound(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	fr := service.NewFriend(pool, q, events.NewBus())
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
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	fr := service.NewFriend(pool, q, events.NewBus())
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

func TestFriend_SendRequest_Self(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	fr := service.NewFriend(pool, q, events.NewBus())
	a := testdb.MakeUser(t, ctx, pool, "a@x.com", "A")
	if err := fr.SendRequest(ctx, a, a); err != service.ErrSelfTarget {
		t.Fatalf("want ErrSelfTarget, got %v", err)
	}
}

func TestFriend_SendRequest_BlockedByPeer(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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

func TestFriend_RemoveFriend_KeepsConversation(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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

func TestFriend_Block_DeletesInterUserInvitations(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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
