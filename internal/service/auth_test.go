//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestAuth_RegisterLoginLogout(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	svc := service.NewAuth(pool, q)

	ctx := context.Background()

	user, err := svc.Register(ctx, "alice@example.com", "Alice", "hunter2")
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, user.ID)

	token, _, err := svc.Login(ctx, "alice@example.com", "hunter2")
	require.NoError(t, err)
	require.NotEmpty(t, token)

	got, err := svc.ValidateSession(ctx, token)
	require.NoError(t, err)
	require.Equal(t, user.ID, got.ID)

	require.NoError(t, svc.Logout(ctx, token))
	_, err = svc.ValidateSession(ctx, token)
	require.Error(t, err)
}

func TestAuth_LoginRejectsBadPassword(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	svc := service.NewAuth(pool, q)
	ctx := context.Background()

	_, err := svc.Register(ctx, "bob@example.com", "Bob", "right")
	require.NoError(t, err)
	_, _, err = svc.Login(ctx, "bob@example.com", "wrong")
	require.ErrorIs(t, err, service.ErrInvalidCredentials)
}

func TestAuth_RegisterRejectsDuplicateEmail(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	svc := service.NewAuth(pool, q)
	ctx := context.Background()

	_, err := svc.Register(ctx, "carol@example.com", "Carol", "pw")
	require.NoError(t, err)
	_, err = svc.Register(ctx, "carol@example.com", "Carol2", "pw")
	require.ErrorIs(t, err, service.ErrEmailTaken)
}
