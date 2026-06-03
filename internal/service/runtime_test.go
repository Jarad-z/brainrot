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

	rt = rt.WithWorkspace(ws) // exercise the owner-role check in Revoke

	owner, _ := auth.Register(ctx, "o@y", "O", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "w2")
	tok, _, _ := rt.IssueInstallToken(ctx, w.ID, owner.ID, 1*time.Hour)
	r, secret, _ := rt.Register(ctx, tok, "h", "linux", "amd64", "Mac")

	require.NoError(t, rt.VerifySecret(ctx, r.ID, secret))
	require.NoError(t, rt.Revoke(ctx, r.ID, owner.ID, w.ID))
	require.ErrorIs(t, rt.VerifySecret(ctx, r.ID, secret), service.ErrRuntimeRevoked)
}

// TestRuntime_RevokeEnforcesOwnerAndWorkspace proves SEC-5: Revoke co-locates
// authz instead of trusting a (non-existent) handler check. A non-owner caller
// is rejected, and a runtime in a different workspace cannot be revoked even
// with a valid runtime id + the caller's own (wrong) workspace id.
func TestRuntime_RevokeEnforcesOwnerAndWorkspace(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	rt := service.NewRuntime(pool, q).WithWorkspace(ws)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "owner@sec5", "Owner", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "sec5-a")
	tok, _, _ := rt.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	r, secret, _ := rt.Register(ctx, tok, "h", "linux", "amd64", "Mac")

	// A viewer (non-owner) member of the same workspace is rejected.
	viewer, _ := auth.Register(ctx, "viewer@sec5", "Viewer", "pwpw1234")
	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	require.ErrorIs(t, rt.Revoke(ctx, r.ID, viewer.ID, w.ID), service.ErrForbidden)
	// Runtime is untouched — its secret still validates.
	require.NoError(t, rt.VerifySecret(ctx, r.ID, secret))

	// An owner of a *different* workspace cannot revoke this runtime. Two
	// independent guards each block it:
	//   - Passing w.ID: the role check is against w.ID, where `other` has no
	//     role → ErrForbidden.
	//   - Passing their own w2.ID (where they ARE owner, so the role check
	//     passes): the workspace-scoped UPDATE matches zero rows because the
	//     runtime lives in w.ID → ErrRuntimeUnknown. This proves the
	//     workspace_id predicate, not just the role check, is load-bearing.
	other, _ := auth.Register(ctx, "other@sec5", "Other", "pwpw1234")
	w2, _ := ws.Create(ctx, other.ID, "W2", "sec5-b")
	require.ErrorIs(t, rt.Revoke(ctx, r.ID, other.ID, w.ID), service.ErrForbidden)
	require.ErrorIs(t, rt.Revoke(ctx, r.ID, other.ID, w2.ID), service.ErrRuntimeUnknown)
	require.NoError(t, rt.VerifySecret(ctx, r.ID, secret))

	// The real owner, with the correct workspace, succeeds.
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
