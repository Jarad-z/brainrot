//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestTask_CreateAndStatus(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	u, _ := authS.Register(ctx, "u@x", "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wt")
	p, _ := pjS.Create(ctx, u.ID, w.ID, "P", "")

	tc, err := tkS.Create(ctx, u.ID, p.ID, "T1", "", 0)
	require.NoError(t, err)
	require.Equal(t, "open", tc.Status)

	require.NoError(t, tkS.SetStatus(ctx, u.ID, tc.ID, "done"))

	rows, err := tkS.List(ctx, u.ID, p.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "done", rows[0].Status)
	require.False(t, rows[0].Busy)
}

func TestTask_ViewerCannotCreate(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@y", "O", "pwpw1234")
	viewer, _ := authS.Register(ctx, "v@y", "V", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wt2")
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")

	_, err := tkS.Create(ctx, viewer.ID, p.ID, "T", "", 0)
	require.ErrorIs(t, err, service.ErrForbidden)
}
