//go:build integration

package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// TestRunComplete_DoesNotOverwriteUserCancel proves CB-3: a run that the user
// canceled must not be resurrected to "done"/"failed" by a daemon's late
// Complete call, and that no-op completion must fire NO side effects —
// no RunCompleted event, no promoteQueued, and no auto cross-card callback.
//
// This is exactly the check-then-act race the in-Go terminal guard in
// Run.Complete could not close on its own: a concurrent user cancel
// (Task.CancelActiveRun, its own tx) commits between Run.Complete's GetRun read
// and the FinishRun write. The fix makes FinishRun conditional
// (AND status NOT IN ('done','failed','canceled')) and bails Complete on zero
// rows affected. Here we simulate the lost race by canceling FIRST, then calling
// Complete — the in-Go guard already short-circuits when the read is fresh, so
// the test also exercises the conditional write directly via a second run whose
// in-Go guard is deliberately bypassed.
func TestRunComplete_DoesNotOverwriteUserCancel(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	msgS := service.NewMessage(pool, q, wsS, agS).WithBus(bus)
	runS := service.NewRun(pool, q).WithBus(bus)
	ctx := context.Background()

	// Subscribe to the bus before any completion so we can assert the absence of
	// a RunCompleted event for the no-op Complete.
	stop := make(chan struct{})
	defer close(stop)
	evCh := bus.Subscribe(stop)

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

	// Sub-card with auto_callback ON: a *successful* Complete would post a
	// BRAINROT_CALLBACK to the main card. After a cancel, none must appear.
	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)
	require.NoError(t, q.SetTaskAutoCallback(ctx, dbgen.SetTaskAutoCallbackParams{ID: sub.ID, AutoCallback: true}))

	// Enqueue a run on the sub-card and give it an assistant_text so that, were a
	// callback to (wrongly) fire, it would carry real text — making a spurious
	// callback unmistakable.
	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	runID := runs[0].RunID
	_, err = runS.AppendAgentMessage(ctx, r.ID, runID, 1, map[string]any{
		"type":    "assistant_text",
		"payload": `{"text":"work that the user then canceled"}`,
	})
	require.NoError(t, err)

	// User cancels the active run (its own tx, sets status='canceled').
	_, _, err = tkS.CancelActiveRun(ctx, owner.ID, sub.ID)
	require.NoError(t, err)

	canceled, err := q.GetRun(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, "canceled", canceled.Status, "precondition: run is canceled")

	// Drain any events produced by the cancel/enqueue so far so the assertion
	// below only sees events emitted by the late Complete.
	drain(evCh)

	// Daemon's late Complete arrives AFTER the cancel committed. It must no-op:
	// status stays canceled, no error overwrites, no side effects fire.
	require.NoError(t, runS.Complete(ctx, r.ID, runID, "done", "", ""))

	// 1) The cancel survives the late "done".
	after, err := q.GetRun(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, "canceled", after.Status,
		"a late Complete(done) must not overwrite a user cancel (CB-3)")

	// 2) No auto cross-card callback was posted to the main card for the no-op.
	msgs, err := q.ListMessagesByCard(ctx, main.ID)
	require.NoError(t, err)
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(string(m.Content), "BRAINROT_CALLBACK") {
			t.Fatalf("no-op Complete must not fire the auto cross-card callback; found a BRAINROT_CALLBACK on the main card")
		}
	}

	// 3) No RunCompleted event was published for the no-op Complete.
	for {
		select {
		case ev := <-evCh:
			if ev.Type == events.RunCompleted {
				t.Fatalf("no-op Complete must not publish a RunCompleted event")
			}
		case <-time.After(150 * time.Millisecond):
			return
		}
	}
}

// TestFinishRun_NoOpsWhenAlreadyTerminal proves the SQL-level barrier directly:
// FinishRun must be conditional and report rows affected, so the in-Go guard in
// Run.Complete is not the sole defense against the race. This is the layer the
// CB-3 fix adds beneath the (fast-path) Go guard.
func TestFinishRun_NoOpsWhenAlreadyTerminal(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wm")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)

	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	runID := runs[0].RunID

	// First terminal write succeeds and reports exactly one affected row.
	n, err := q.FinishRun(ctx, dbgen.FinishRunParams{ID: runID, Status: "canceled"})
	require.NoError(t, err)
	require.Equal(t, int64(1), n, "first FinishRun on a non-terminal run updates one row")

	// Second write attempting to flip it to done must no-op: zero rows affected
	// and the status stays canceled.
	n, err = q.FinishRun(ctx, dbgen.FinishRunParams{ID: runID, Status: "done"})
	require.NoError(t, err)
	require.Equal(t, int64(0), n, "FinishRun must no-op (0 rows) when the run is already terminal")

	got, err := q.GetRun(ctx, runID)
	require.NoError(t, err)
	require.Equal(t, "canceled", got.Status, "conditional FinishRun must not overwrite a terminal status")
}

// drain empties any buffered events currently on the channel without blocking.
func drain(ch <-chan events.Event) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}
