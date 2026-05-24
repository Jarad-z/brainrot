//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestWSInvite_RequiresFriendship(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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

func TestWSInvite_AcceptAddsMember(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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
