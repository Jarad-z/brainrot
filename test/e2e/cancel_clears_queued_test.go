//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
)

// TestE2E_CancelClearsQueuedMessages reproduces the "zombie queued message"
// bug: if a user cancels an active run while a message is queued behind it,
// the queued message must NOT be promoted into a new run by a *later*
// successful run on the same card. Cancel should clear the queued flag on
// every message on the card.
func TestE2E_CancelClearsQueuedMessages(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "ccq@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-ccq")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)

	// 3-second delay gives the test enough time to detect "claimed" and issue
	// cancel before run_1 finishes. run_3 ("@z three") uses the same script
	// but the 15-second wait below is ample for it to complete.
	h.StartDaemon(ctx, "d", scriptSleepThenReply(3*time.Second, "reply"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "z", Name: "Z",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// First mention — starts run_1.
	_, runs1, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@z one", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)

	// Second mention — queued behind run_1.
	_, runs2, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@z two", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 0, "second message must be queued, not enqueued")

	// Wait until run_1 is claimed/running so cancel hits a live row.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && (all[0].Status == "claimed" || all[0].Status == "running")
	}, 5*time.Second, 100*time.Millisecond)

	// Cancel run_1. After this, "@z two" must no longer be queued.
	_, _, err = h.Task.CancelActiveRun(ctx, owner.ID, card.ID)
	require.NoError(t, err)

	// run_1 reaches canceled.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) >= 1 && all[0].Status == "canceled"
	}, 5*time.Second, 100*time.Millisecond)

	// Third mention — should start run_2 directly (no active run exists).
	_, runs3, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@z three", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs3, 1, "post-cancel new mention must start a fresh run")

	// Wait for run_2 to complete (status=done) so promoteQueued has a chance
	// to misbehave.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		if len(all) < 2 {
			return false
		}
		// ListRunsByCard returns newest first (ORDER BY created_at DESC).
		return all[0].Status == "done"
	}, 15*time.Second, 200*time.Millisecond)

	// Give promoteQueued a window to misbehave: if cancel did NOT clear the
	// queued flag on "@z two", run_2's Complete would have promoted it into
	// a brand new run_3 here.
	time.Sleep(1 * time.Second)

	all, err := h.Run.ListByCard(ctx, card.ID)
	require.NoError(t, err)
	require.Lenf(t, all, 2,
		"expected exactly 2 runs (canceled + done); found %d — zombie queued message was resurrected: %+v",
		len(all), all)

	// newest-first ordering (ListRunsByCard uses ORDER BY created_at DESC):
	// all[0] = run_2 (started by "@z three"), all[1] = run_1 (canceled).
	require.Equal(t, "done", all[0].Status, "run_2 (post-cancel new mention) must be done")
	require.Equal(t, "canceled", all[1].Status, "run_1 must remain canceled")
}
