//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
)

func TestE2E_QueueAutoPromoteOnDone(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "q@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-q")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)
	h.StartDaemon(ctx, "d", scriptSleepThenReply(700*time.Millisecond, "first done"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "q", Name: "Q",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// First mention.
	msg1, runs1, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@q one", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)
	require.NotEqual(t, msg1.ID.String(), "00000000-0000-0000-0000-000000000000")

	// Immediate second mention — should be queued, no new run yet.
	msg2, runs2, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@q two", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 0, "second message must not enqueue while active run exists")
	require.NotEqual(t, msg2.ID.String(), "00000000-0000-0000-0000-000000000000")

	// Eventually two runs exist, both done.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		if len(all) < 2 {
			return false
		}
		for _, r := range all {
			if r.Status != "done" {
				return false
			}
		}
		return true
	}, 20*time.Second, 200*time.Millisecond)
}

func TestE2E_QueueNoPromoteOnCanceled(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "qc@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-qc")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)
	h.StartDaemon(ctx, "d", scriptSleepThenReply(5*time.Second, "won't see"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "qc", Name: "QC",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	_, runs1, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@qc one", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)

	_, runs2, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@qc two", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 0)

	// Wait until first run is claimed or running.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && (all[0].Status == "claimed" || all[0].Status == "running")
	}, 5*time.Second, 100*time.Millisecond)

	// Cancel.
	_, _, err = h.Task.CancelActiveRun(ctx, owner.ID, card.ID)
	require.NoError(t, err)

	// First run reaches canceled.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) >= 1 && all[0].Status == "canceled"
	}, 5*time.Second, 100*time.Millisecond)

	// Give promote code a window to misbehave.
	time.Sleep(1 * time.Second)
	all, err := h.Run.ListByCard(ctx, card.ID)
	require.NoError(t, err)
	require.Lenf(t, all, 1, "canceled run must not auto-promote queued message; got runs=%+v", all)
}
