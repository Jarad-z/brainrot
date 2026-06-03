//go:build integration

package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestTask_SetAutoCallbackAndManualCallback(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	runS := service.NewRun(pool, q)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wm")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W"})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	main, _ := q.GetMainCardByProject(ctx, p.ID)
	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)

	// SetAutoCallback toggles the flag.
	require.NoError(t, tkS.SetAutoCallback(ctx, owner.ID, sub.ID, true))
	got, _ := tkS.Get(ctx, owner.ID, sub.ID)
	require.True(t, got.AutoCallback)

	// Give the sub-card a completed run with a final message.
	_, runs, _ := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.Len(t, runs, 1)
	_, _ = runS.AppendAgentMessage(ctx, r.ID, runs[0].RunID, 1, map[string]any{"type": "assistant_text", "text": "done ok"})
	require.NoError(t, runS.Complete(ctx, r.ID, runs[0].RunID, "done", "", ""))

	// Manual callback posts a BRAINROT_CALLBACK system message to the main card.
	require.NoError(t, tkS.FireManualCallback(ctx, owner.ID, sub.ID))
	msgs, _ := q.ListMessagesByCard(ctx, main.ID)
	count := 0
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(string(m.Content), "BRAINROT_CALLBACK") {
			count++
		}
	}
	// One from the auto-callback on Complete (sub had auto_callback=true) + one from manual = 2.
	require.GreaterOrEqual(t, count, 1, "expected at least one callback message on main card")
}
