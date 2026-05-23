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

func TestConv_Send_RequiresFriend(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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
	pool := testdb.Start(t)
	q := dbgen.New(pool)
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
	if msg.Body != "hi there" || msg.SenderID == nil || *msg.SenderID != a {
		t.Fatalf("bad msg: %+v", msg)
	}
}
