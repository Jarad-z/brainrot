//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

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

func TestConv_ListConversations_UnreadCount(t *testing.T) {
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

func TestConv_MarkRead_Monotonic(t *testing.T) {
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
