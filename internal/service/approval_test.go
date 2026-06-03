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

func TestApproval_OnlyOnePendingPerRun(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	ctx := context.Background()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	apS := service.NewApproval(pool, q)

	owner, _ := authS.Register(ctx, "o@ap", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wap")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "ap", Name: "Ap",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)
	var runID string
	require.NoError(t, pool.QueryRow(ctx, `
INSERT INTO agent_task_queue (workspace_id, task_card_id, agent_id, runtime_id, agent_snapshot)
VALUES ($1,$2,$3,$4,'{}') RETURNING id`,
		w.ID, card.ID, ag.ID, r.ID).Scan(&runID))

	a1, err := apS.Request(ctx, r.ID, runID, "Bash", map[string]any{"command": "ls"}, time.Hour)
	require.NoError(t, err)
	require.NotEmpty(t, a1.ID.String())

	_, err = apS.Request(ctx, r.ID, runID, "Bash", map[string]any{"command": "rm"}, time.Hour)
	require.ErrorIs(t, err, service.ErrApprovalAlreadyPending)

	_, err = apS.Decide(ctx, a1.ID, owner.ID, "approved", "")
	require.NoError(t, err)

	a2, err := apS.Request(ctx, r.ID, runID, "Write", map[string]any{"path": "x"}, time.Hour)
	require.NoError(t, err)
	require.NotEqual(t, a1.ID, a2.ID)
}
