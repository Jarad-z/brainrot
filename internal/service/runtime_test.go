//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestRuntime_IssueAndConsumeInstallToken(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	rt := service.NewRuntime(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "o@x", "O", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "w1")

	tok, _, err := rt.IssueInstallToken(ctx, w.ID, owner.ID, 1*time.Hour)
	require.NoError(t, err)
	require.NotEmpty(t, tok)

	r, secret, err := rt.Register(ctx, tok, "host1", "linux", "amd64", "Mac")
	require.NoError(t, err)
	require.NotEmpty(t, secret)
	require.Equal(t, w.ID, r.WorkspaceID)

	// Second register with same token must fail (single-use enforcement)
	_, _, err = rt.Register(ctx, tok, "host2", "linux", "amd64", "Mac2")
	require.ErrorIs(t, err, service.ErrInstallTokenInvalid)
}

func TestRuntime_RevokedSecretRejected(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	rt := service.NewRuntime(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "o@y", "O", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "w2")
	tok, _, _ := rt.IssueInstallToken(ctx, w.ID, owner.ID, 1*time.Hour)
	r, secret, _ := rt.Register(ctx, tok, "h", "linux", "amd64", "Mac")

	require.NoError(t, rt.VerifySecret(ctx, r.ID, secret))
	require.NoError(t, rt.Revoke(ctx, r.ID, owner.ID, w.ID))
	require.ErrorIs(t, rt.VerifySecret(ctx, r.ID, secret), service.ErrRuntimeRevoked)
}

func TestRuntime_HeartbeatUpdatesOnlineAndCapacity(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	rt := service.NewRuntime(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "o@h", "O", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "wh")
	tok, _, _ := rt.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	r, _, _ := rt.Register(ctx, tok, "h", "linux", "amd64", "Mac")

	require.NoError(t, rt.Heartbeat(ctx, r.ID, true, nil))
	got, err := rt.Get(ctx, r.ID)
	require.NoError(t, err)
	require.True(t, got.Online)
	require.Equal(t, int32(8), got.Capacity) // unchanged (registration default)

	newCap := int32(16)
	require.NoError(t, rt.Heartbeat(ctx, r.ID, true, &newCap))
	got, _ = rt.Get(ctx, r.ID)
	require.Equal(t, int32(16), got.Capacity)
}

func TestRuntime_SetOnline_FlipsImmediately(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@rt-online", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "rt-online")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")

	// Fresh runtime starts offline (no heartbeat yet).
	got, err := rtSvc.Get(ctx, r.ID)
	require.NoError(t, err)
	require.False(t, got.Online)

	// Flip online (simulating WS connect).
	require.NoError(t, rtSvc.SetOnline(ctx, r.ID, true))
	got, _ = rtSvc.Get(ctx, r.ID)
	require.True(t, got.Online)

	// Flip back (simulating WS disconnect).
	require.NoError(t, rtSvc.SetOnline(ctx, r.ID, false))
	got, _ = rtSvc.Get(ctx, r.ID)
	require.False(t, got.Online)
}
