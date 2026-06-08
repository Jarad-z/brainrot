//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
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

// TestClaimTasks_MintsProjectScopedPAT proves Task 7 (B closes the loop): the
// per-run agent PAT minted by ClaimTasks is scoped to the run's project, so the
// project-scope guards added in earlier tasks actually fire. We build the full
// enqueue→claim stack (mirroring TestCallback_EnqueuesJeffRunWhenBound), wire
// the Runtime with .WithAuth so a token is actually minted, claim the pending
// run, then validate that the minted token resolves to a User whose
// RunProjectID equals the claimed run's project.
func TestClaimTasks_MintsProjectScopedPAT(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q).WithAuth(authS) // WithAuth → ClaimTasks mints a PAT
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	ctx := context.Background()

	email := "o+" + uuid.NewString() + "@scope"
	owner, _ := authS.Register(ctx, email, "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "ws-scope-"+uuid.NewString()[:8])
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, err := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	require.NoError(t, err)

	ag, err := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W",
	})
	require.NoError(t, err)

	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner.ID, p.ID, "Card", "", 0)
	require.NoError(t, err)

	// Enqueue a pending run for the worker on a card in project p.
	_, runs, err := msgS.AppendUser(ctx, owner.ID, card.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	claimed, err := rtS.ClaimTasks(ctx, r.ID, 1)
	require.NoError(t, err)
	require.Len(t, claimed, 1)
	require.NotEmpty(t, claimed[0].BrainrotToken, "ClaimTasks must mint a PAT when WithAuth is wired")
	require.Equal(t, p.ID, claimed[0].ProjectID)
	require.NotEqual(t, uuid.Nil, claimed[0].ProjectID)

	// The minted token must validate AND be scoped to the run's project.
	u, err := authS.ValidatePAT(ctx, claimed[0].BrainrotToken)
	require.NoError(t, err)
	require.NotNil(t, u.RunProjectID, "per-run PAT must carry a project scope")
	require.Equal(t, claimed[0].ProjectID, *u.RunProjectID)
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
