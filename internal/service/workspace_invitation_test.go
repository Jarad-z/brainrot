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
