//go:build integration

package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	authpkg "github.com/zhangtema/brainrot/internal/auth"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// setupAuthAndUser is a tiny harness for the PAT tests below — registers a
// fresh user so each test starts with a known principal.
func setupAuthAndUser(t *testing.T) (*service.Auth, service.User, context.Context) {
	t.Helper()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	svc := service.NewAuth(pool, q)
	ctx := context.Background()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	u, err := svc.Register(ctx, "pat-"+suffix+"@example.com", "PAT User", "hunter2-long")
	require.NoError(t, err)
	return svc, u, ctx
}

func TestPAT_CreateListValidate(t *testing.T) {
	svc, u, ctx := setupAuthAndUser(t)

	// Mint a token.
	res, err := svc.CreatePAT(ctx, u.ID, "laptop CLI", nil, nil)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(res.Token, authpkg.PATPrefix))
	require.Equal(t, "laptop CLI", res.Name)
	require.NotEmpty(t, res.Prefix)
	require.Len(t, res.Prefix, authpkg.PATIdentLen)

	// Validate brings it back to the same user.
	gotUser, err := svc.ValidatePAT(ctx, res.Token)
	require.NoError(t, err)
	require.Equal(t, u.ID, gotUser.ID)

	// List shows the row without plaintext or hash.
	rows, err := svc.ListPATs(ctx, u.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "laptop CLI", rows[0].Name)
	require.Equal(t, res.Prefix, rows[0].Prefix)
}

func TestPAT_RevokedTokenRejected(t *testing.T) {
	svc, u, ctx := setupAuthAndUser(t)

	res, err := svc.CreatePAT(ctx, u.ID, "to revoke", nil, nil)
	require.NoError(t, err)

	require.NoError(t, svc.RevokePAT(ctx, u.ID, res.ID))

	_, err = svc.ValidatePAT(ctx, res.Token)
	require.ErrorIs(t, err, service.ErrPATInvalid)
}

func TestPAT_ExpiredTokenRejected(t *testing.T) {
	svc, u, ctx := setupAuthAndUser(t)

	past := time.Now().Add(-time.Hour)
	// The service has no client-side validation that expires_at is in the
	// future (handler enforces it). Insert one directly via service to
	// confirm the DB query honours the expiry filter.
	res, err := svc.CreatePAT(ctx, u.ID, "expired", &past, nil)
	require.NoError(t, err)

	_, err = svc.ValidatePAT(ctx, res.Token)
	require.ErrorIs(t, err, service.ErrPATInvalid)
}

func TestPAT_RevokeDoesNotLeakCrossUser(t *testing.T) {
	svc, u1, ctx := setupAuthAndUser(t)
	// Second user with a token Alice tries to revoke.
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	u2, err := svc.Register(ctx, "other-"+suffix+"@example.com", "Other", "hunter2-long")
	require.NoError(t, err)
	res, err := svc.CreatePAT(ctx, u2.ID, "Bob's token", nil, nil)
	require.NoError(t, err)

	// Alice tries to revoke Bob's token. The query is scoped by user_id, so
	// alice's call updates zero rows and the service returns ErrPATNotFound
	// (not distinguishable from "no such id" — by design, see RevokePAT
	// docstring). The token must still validate for Bob.
	err = svc.RevokePAT(ctx, u1.ID, res.ID)
	require.ErrorIs(t, err, service.ErrPATNotFound)

	gotUser, err := svc.ValidatePAT(ctx, res.Token)
	require.NoError(t, err)
	require.Equal(t, u2.ID, gotUser.ID)
}

func TestPAT_ListShowsRevokedRowsToo(t *testing.T) {
	svc, u, ctx := setupAuthAndUser(t)

	r1, err := svc.CreatePAT(ctx, u.ID, "active", nil, nil)
	require.NoError(t, err)
	r2, err := svc.CreatePAT(ctx, u.ID, "to-be-revoked", nil, nil)
	require.NoError(t, err)
	require.NoError(t, svc.RevokePAT(ctx, u.ID, r2.ID))

	rows, err := svc.ListPATs(ctx, u.ID)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	// We don't assume order beyond "newest first" — accept either order
	// and confirm revoked_at is set only on one.
	var activeSeen, revokedSeen bool
	for _, r := range rows {
		switch r.ID {
		case r1.ID:
			activeSeen = true
			require.Nil(t, r.RevokedAt)
		case r2.ID:
			revokedSeen = true
			require.NotNil(t, r.RevokedAt)
		}
	}
	require.True(t, activeSeen)
	require.True(t, revokedSeen)
}

func TestPAT_LastUsedAtUpdatesOnValidate(t *testing.T) {
	svc, u, ctx := setupAuthAndUser(t)

	res, err := svc.CreatePAT(ctx, u.ID, "track-last-used", nil, nil)
	require.NoError(t, err)
	require.Nil(t, res.LastUsedAt)

	// Validate once → last_used_at populates ASYNCHRONOUSLY (detached
	// goroutine, see ValidatePAT comment). Poll briefly for it to land.
	_, err = svc.ValidatePAT(ctx, res.Token)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		rows, err := svc.ListPATs(ctx, u.ID)
		if err != nil || len(rows) != 1 {
			return false
		}
		return rows[0].LastUsedAt != nil
	}, 2*time.Second, 50*time.Millisecond, "last_used_at never populated")
}

// TestPAT_ScopedToProject_RoundTrips mints a per-run agent PAT scoped to a
// project and confirms ValidatePAT carries the scope back onto the User. The
// full service stack (workspace + project) is built here because the shared
// setupAuthAndUser harness only registers a user, not a project.
func TestPAT_ScopedToProject_RoundTrips(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	ctx := context.Background()

	u, err := authS.Register(ctx, "scoped-"+strings.ReplaceAll(uuid.NewString(), "-", "")+"@x.com", "U", "hunter2-long")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, u.ID, "W", "wt")
	require.NoError(t, err)
	p, err := pjS.Create(ctx, u.ID, w.ID, "P", "")
	require.NoError(t, err)

	res, err := authS.CreatePAT(ctx, u.ID, "agent-run-test", nil, &p.ID)
	require.NoError(t, err)

	got, err := authS.ValidatePAT(ctx, res.Token)
	require.NoError(t, err)
	require.NotNil(t, got.RunProjectID)
	require.Equal(t, p.ID, *got.RunProjectID)
}

// TestPAT_Unscoped_HasNilProject confirms an unscoped (human/CLI) PAT — minted
// with a nil runProjectID — validates with a nil RunProjectID, i.e. nil in ==
// unchanged behavior out.
func TestPAT_Unscoped_HasNilProject(t *testing.T) {
	svc, u, ctx := setupAuthAndUser(t)
	res, err := svc.CreatePAT(ctx, u.ID, "human-cli", nil, nil)
	require.NoError(t, err)
	got, err := svc.ValidatePAT(ctx, res.Token)
	require.NoError(t, err)
	require.Nil(t, got.RunProjectID)
}
