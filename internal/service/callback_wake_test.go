//go:build integration

package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// TestWakeManagerAgent covers the shared wake-Jeff helper extracted by IMP-1.
// Both the auto path (Run.triggerCrossCardCallback) and the manual path
// (Task.FireManualCallback) now delegate to wakeManagerAgent, so this single
// test pins the helper's behavior in one place: it enqueues a run for the bound
// manager, degrades to message-only when the manager is unbound, and dedupes a
// second call via ON CONFLICT DO NOTHING. The end-to-end callback paths through
// both callers remain covered by jeff_wake_test.go / callback_trigger_test.go /
// task_callback_test.go.
func TestWakeManagerAgent(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := NewAuth(pool, q)
	wsS := NewWorkspace(pool, q)
	rtS := NewRuntime(pool, q)
	pjS := NewProject(pool, q, wsS)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "wake@m", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "wm")
	require.NoError(t, err)

	t.Run("bound manager enqueues exactly one run, dedupes the second", func(t *testing.T) {
		// Register a runtime BEFORE Project.Create so Jeff binds to it.
		tok, _, err := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
		require.NoError(t, err)
		_, _, err = rtS.Register(ctx, tok, "hb", "linux", "amd64", "M")
		require.NoError(t, err)

		p, err := pjS.Create(ctx, owner.ID, w.ID, "P-bound", "")
		require.NoError(t, err)
		main, err := q.GetMainCardByProject(ctx, p.ID)
		require.NoError(t, err)
		require.NotNil(t, main.ManagerAgentID)
		jeffID := *main.ManagerAgentID
		jeff, err := q.GetAgent(ctx, jeffID)
		require.NoError(t, err)
		require.NotNil(t, jeff.RuntimeID, "precondition: Jeff bound to creator runtime")

		// A trigger message on the main card (the helper sets it as trigger_message_id).
		trigMsg, err := q.InsertSystemMessage(ctx, dbgen.InsertSystemMessageParams{
			TaskCardID: main.ID,
			Content:    []byte(`{"text":"trigger"}`),
		})
		require.NoError(t, err)

		// First wake → exactly one Jeff run enqueued, carrying the passed workspace,
		// runtime and trigger message id.
		wakeManagerAgent(ctx, q, w.ID, main, trigMsg.ID, uuid.New())
		mainRuns, err := q.ListRunsByCard(ctx, main.ID)
		require.NoError(t, err)
		var jeffRuns []dbgen.AgentTaskQueue
		for _, mr := range mainRuns {
			if mr.AgentID == jeffID {
				jeffRuns = append(jeffRuns, mr)
			}
		}
		require.Len(t, jeffRuns, 1, "bound manager must get exactly one enqueued run")
		require.Equal(t, w.ID, jeffRuns[0].WorkspaceID, "run must carry the workspace passed to the helper")
		require.NotNil(t, jeffRuns[0].RuntimeID)
		require.Equal(t, *jeff.RuntimeID, jeffRuns[0].RuntimeID, "run must target Jeff's bound runtime")
		require.NotNil(t, jeffRuns[0].TriggerMessageID)
		require.Equal(t, trigMsg.ID, *jeffRuns[0].TriggerMessageID, "run must carry the trigger message id")

		// Second wake while the first run is still active → ON CONFLICT DO NOTHING,
		// no second run enqueued (dedupe), and the helper still returns cleanly.
		trigMsg2, err := q.InsertSystemMessage(ctx, dbgen.InsertSystemMessageParams{
			TaskCardID: main.ID,
			Content:    []byte(`{"text":"trigger2"}`),
		})
		require.NoError(t, err)
		wakeManagerAgent(ctx, q, w.ID, main, trigMsg2.ID, uuid.New())
		mainRuns, err = q.ListRunsByCard(ctx, main.ID)
		require.NoError(t, err)
		count := 0
		for _, mr := range mainRuns {
			if mr.AgentID == jeffID {
				count++
			}
		}
		require.Equal(t, 1, count, "second wake must be deduped while a run is active")
	})

	t.Run("unbound manager degrades to message-only (no enqueue)", func(t *testing.T) {
		// Project created in a workspace with NO runtime → Jeff stays unbound.
		w2, err := wsS.Create(ctx, owner.ID, "W2", "wm2")
		require.NoError(t, err)
		p, err := pjS.Create(ctx, owner.ID, w2.ID, "P-unbound", "")
		require.NoError(t, err)
		main, err := q.GetMainCardByProject(ctx, p.ID)
		require.NoError(t, err)
		require.NotNil(t, main.ManagerAgentID)
		jeffID := *main.ManagerAgentID
		jeff, err := q.GetAgent(ctx, jeffID)
		require.NoError(t, err)
		require.Nil(t, jeff.RuntimeID, "precondition: Jeff unbound")

		trigMsg, err := q.InsertSystemMessage(ctx, dbgen.InsertSystemMessageParams{
			TaskCardID: main.ID,
			Content:    []byte(`{"text":"trigger"}`),
		})
		require.NoError(t, err)

		// Must not panic and must not enqueue anything for the unbound manager.
		wakeManagerAgent(ctx, q, w2.ID, main, trigMsg.ID, uuid.New())
		mainRuns, err := q.ListRunsByCard(ctx, main.ID)
		require.NoError(t, err)
		for _, mr := range mainRuns {
			require.NotEqual(t, jeffID, mr.AgentID, "unbound manager must not be enqueued")
		}
	})
}
