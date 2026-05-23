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
