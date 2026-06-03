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

// TestProjectCreate_BindsJeffToCreatorRuntime: when the creator already has an
// active runtime in the workspace, Project.Create binds the built-in Jeff to it.
func TestProjectCreate_BindsJeffToCreatorRuntime(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wm")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, err := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	require.NoError(t, err)

	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)

	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)
	require.NotNil(t, main.ManagerAgentID)
	jeff, err := q.GetAgent(ctx, *main.ManagerAgentID)
	require.NoError(t, err)
	require.NotNil(t, jeff.RuntimeID, "Jeff must be bound to the creator's active runtime")
	require.Equal(t, r.ID, *jeff.RuntimeID)
}

// TestProjectCreate_JeffUnboundWhenNoRuntime: creator has no runtime in the
// workspace → Jeff stays unbound (RuntimeID == nil), no error.
func TestProjectCreate_JeffUnboundWhenNoRuntime(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wm")

	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)

	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)
	require.NotNil(t, main.ManagerAgentID)
	jeff, err := q.GetAgent(ctx, *main.ManagerAgentID)
	require.NoError(t, err)
	require.Nil(t, jeff.RuntimeID, "Jeff must stay unbound when creator has no runtime")
}

// TestCallback_EnqueuesJeffRunWhenBound: bound Jeff + a sub-card with
// auto_callback runs to done → the main card gets a Jeff run enqueued.
func TestCallback_EnqueuesJeffRunWhenBound(t *testing.T) {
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
	// Runtime registered BEFORE Project.Create → Jeff is bound.
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)
	require.NotNil(t, main.ManagerAgentID)
	jeffID := *main.ManagerAgentID

	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)
	require.NoError(t, q.SetTaskAutoCallback(ctx, dbgen.SetTaskAutoCallbackParams{ID: sub.ID, AutoCallback: true}))

	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	_, err = runS.AppendAgentMessage(ctx, r.ID, runs[0].RunID, 1, map[string]any{
		"type":    "assistant_text",
		"payload": `{"text":"all done, branch ready"}`,
	})
	require.NoError(t, err)
	require.NoError(t, runS.Complete(ctx, r.ID, runs[0].RunID, "done", "", ""))

	// The main card must now have a run for Jeff (the cross-card wake).
	mainRuns, err := q.ListRunsByCard(ctx, main.ID)
	require.NoError(t, err)
	jeffRuns := 0
	for _, mr := range mainRuns {
		if mr.AgentID == jeffID {
			jeffRuns++
		}
	}
	require.Equal(t, 1, jeffRuns, "expected exactly one Jeff run enqueued on the main card")
}

// TestCallback_NoEnqueueWhenJeffUnbound: project created BEFORE any runtime →
// Jeff unbound. A worker (with its own runtime, registered after Create) runs
// to done → callback message lands on main card but NO Jeff run is enqueued.
func TestCallback_NoEnqueueWhenJeffUnbound(t *testing.T) {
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
	// Project created with NO runtime yet → Jeff stays unbound.
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)
	require.NotNil(t, main.ManagerAgentID)
	jeffID := *main.ManagerAgentID
	jeff, _ := q.GetAgent(ctx, jeffID)
	require.Nil(t, jeff.RuntimeID, "precondition: Jeff must be unbound")

	// Now register a runtime and create a worker bound to it so the sub-card can run.
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W",
	})

	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)
	require.NoError(t, q.SetTaskAutoCallback(ctx, dbgen.SetTaskAutoCallbackParams{ID: sub.ID, AutoCallback: true}))

	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	_, err = runS.AppendAgentMessage(ctx, r.ID, runs[0].RunID, 1, map[string]any{
		"type":    "assistant_text",
		"payload": `{"text":"done"}`,
	})
	require.NoError(t, err)
	require.NoError(t, runS.Complete(ctx, r.ID, runs[0].RunID, "done", "", ""))

	// Callback system message must have landed (degrade-correctly).
	msgs, err := q.ListMessagesByCard(ctx, main.ID)
	require.NoError(t, err)
	gotCallback := false
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(string(m.Content), "BRAINROT_CALLBACK") {
			gotCallback = true
		}
	}
	require.True(t, gotCallback, "callback system message must land even when Jeff is unbound")

	// But NO Jeff run should be enqueued on the main card.
	mainRuns, err := q.ListRunsByCard(ctx, main.ID)
	require.NoError(t, err)
	for _, mr := range mainRuns {
		require.NotEqual(t, jeffID, mr.AgentID, "unbound Jeff must not be enqueued")
	}
}

// TestCallback_SecondCallbackSkipsEnqueueButKeepsMessage: with Jeff bound, the
// first callback enqueues a Jeff run on the main card. A second callback (Jeff
// already has an active run) hits ON CONFLICT DO NOTHING — its system message
// still lands but no second run is enqueued.
func TestCallback_SecondCallbackSkipsEnqueueButKeepsMessage(t *testing.T) {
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
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)
	require.NotNil(t, main.ManagerAgentID)
	jeffID := *main.ManagerAgentID

	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)

	// First completed run on the sub-card.
	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	_, err = runS.AppendAgentMessage(ctx, r.ID, runs[0].RunID, 1, map[string]any{
		"type":    "assistant_text",
		"payload": `{"text":"first done"}`,
	})
	require.NoError(t, err)
	require.NoError(t, runS.Complete(ctx, r.ID, runs[0].RunID, "done", "", ""))

	// First manual callback → enqueues a Jeff run on the main card.
	require.NoError(t, tkS.FireManualCallback(ctx, owner.ID, sub.ID))

	// Second manual callback → Jeff already has an active run on the main card,
	// so EnqueueTask hits ON CONFLICT DO NOTHING; the system message still lands.
	require.NoError(t, tkS.FireManualCallback(ctx, owner.ID, sub.ID))

	// Exactly ONE Jeff run on the main card.
	mainRuns, err := q.ListRunsByCard(ctx, main.ID)
	require.NoError(t, err)
	jeffRuns := 0
	for _, mr := range mainRuns {
		if mr.AgentID == jeffID {
			jeffRuns++
		}
	}
	require.Equal(t, 1, jeffRuns, "second callback must not enqueue a second Jeff run")

	// But TWO BRAINROT_CALLBACK system messages.
	msgs, err := q.ListMessagesByCard(ctx, main.ID)
	require.NoError(t, err)
	cbMsgs := 0
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(string(m.Content), "BRAINROT_CALLBACK") {
			cbMsgs++
		}
	}
	require.Equal(t, 2, cbMsgs, "both callback system messages must land")
}
