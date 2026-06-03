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

func TestProjectCreate_ProvisionsMainCardAndJeff(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "o@m", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "wm")
	require.NoError(t, err)

	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)

	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)
	require.Equal(t, "main", main.Kind)
	require.NotNil(t, main.ManagerAgentID, "main card must reference a Jeff agent")

	jeff, err := q.GetAgent(ctx, *main.ManagerAgentID)
	require.NoError(t, err)
	require.Equal(t, w.ID, jeff.WorkspaceID)
	require.Contains(t, jeff.Handle, "jeff")
	require.NotEmpty(t, jeff.Instructions)
	// Jeff is the everyone-gets-one default; it must be pinned to Opus 4.7.
	require.True(t, jeff.Model.Valid, "Jeff must have an explicit model")
	require.Equal(t, "claude-opus-4-7", jeff.Model.String)
}
