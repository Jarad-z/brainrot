//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
)

// TestE2E_CancelClearsMultipleQueuedMessages independently verifies the cancel
// fix from two angles the existing TestE2E_CancelClearsQueuedMessages does not
// directly exercise:
//
//  1. **Multi-row clear.** Stack THREE queued messages behind the active run,
//     not one. CancelActiveRun must wipe the queued flag on all of them in
//     the same transaction.
//  2. **Direct DB metadata inspection.** Don't infer correctness from "no
//     zombie run appeared." Read the messages back through ListByCard and
//     assert each user message's metadata JSON does not contain the queued
//     key. This catches a hypothetical bug where the clear missed a row but
//     promoteQueued happened to not pick it up for unrelated timing reasons.
func TestE2E_CancelClearsMultipleQueuedMessages(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "mq@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-mq")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)

	// 3-second daemon script keeps run_1 in-flight long enough for the test
	// to stack queued messages and issue cancel before run_1 finishes.
	h.StartDaemon(ctx, "d", scriptSleepThenReply(3*time.Second, "reply"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "m", Name: "M",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// First mention — starts run_1.
	_, runs1, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@m one", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1, "first mention must start a run")

	// Wait until run_1 is claimed/running before stacking queued messages.
	// (If we stack before the daemon claims, the second message might race
	// the claim and we'd see two runs instead of one + queued.)
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && (all[0].Status == "claimed" || all[0].Status == "running")
	}, 5*time.Second, 100*time.Millisecond)

	// Stack three queued messages behind run_1.
	for _, body := range []string{"@m two", "@m three", "@m four"} {
		_, runs, err := h.Message.AppendUser(ctx, owner.ID, card.ID, body, []string{ag.ID.String()})
		require.NoError(t, err)
		require.Lenf(t, runs, 0, "message %q must be queued, not enqueued", body)
	}

	// Sanity check: at this point the card should have 4 user messages, 3 of
	// which carry metadata.queued=true.
	msgsBefore, err := h.Message.ListByCard(ctx, owner.ID, card.ID)
	require.NoError(t, err)
	queuedBefore := 0
	for _, m := range msgsBefore {
		if m.Role == "user" && hasQueuedFlag(t, m.Metadata) {
			queuedBefore++
		}
	}
	require.Equalf(t, 3, queuedBefore,
		"sanity: expected 3 queued user messages before cancel; got %d (msgs=%+v)",
		queuedBefore, msgsBefore)

	// Cancel run_1.
	_, _, err = h.Task.CancelActiveRun(ctx, owner.ID, card.ID)
	require.NoError(t, err)

	// run_1 reaches canceled.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) >= 1 && all[0].Status == "canceled"
	}, 5*time.Second, 100*time.Millisecond)

	// --- Angle 1: Direct DB metadata inspection. -------------------------
	//
	// Re-list messages. Every user message's metadata must NOT contain the
	// queued key anymore. We assert per-message so a failure message names
	// which row leaked.
	msgsAfter, err := h.Message.ListByCard(ctx, owner.ID, card.ID)
	require.NoError(t, err)
	for _, m := range msgsAfter {
		if m.Role != "user" {
			continue
		}
		require.Falsef(t, hasQueuedFlag(t, m.Metadata),
			"user message %s (content=%q) still has metadata.queued after cancel: %s",
			m.ID, string(m.Content), string(m.Metadata))
	}

	// --- Angle 2: No zombie runs after a new mention completes. ----------
	//
	// Issue a fresh mention; let it run to completion; assert exactly 2 runs
	// (canceled run_1 + done run_2). If any of the 3 stale queued messages
	// had escaped the clear, promoteQueued would have created run_3 (and
	// possibly run_4, run_5 in cascade).
	_, runs2, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@m five", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 1, "post-cancel new mention must start a fresh run")

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		if len(all) < 2 {
			return false
		}
		return all[0].Status == "done"
	}, 15*time.Second, 200*time.Millisecond)

	// Generous probe window: with 3 zombies, promoteQueued would have had to
	// fire 3 times in sequence (each done triggers the next promote). 2s
	// covers worst-case daemon round-trip.
	time.Sleep(2 * time.Second)

	all, err := h.Run.ListByCard(ctx, card.ID)
	require.NoError(t, err)
	require.Lenf(t, all, 2,
		"expected exactly 2 runs (canceled + done); got %d — at least one zombie message was resurrected: %+v",
		len(all), all)
	require.Equal(t, "done", all[0].Status, "run_2 (post-cancel new mention) must be done")
	require.Equal(t, "canceled", all[1].Status, "run_1 must remain canceled")
}

// hasQueuedFlag returns true if the message metadata JSON contains
// "queued": true. Treats absent key, null, false, or empty JSON as "not
// queued" (consistent with NextQueuedMessage's `(metadata->>'queued')::boolean
// = true` filter).
func hasQueuedFlag(t *testing.T, metadata []byte) bool {
	t.Helper()
	if len(metadata) == 0 {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal(metadata, &m); err != nil {
		t.Fatalf("metadata is not valid JSON: %s", string(metadata))
	}
	v, ok := m["queued"]
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}
