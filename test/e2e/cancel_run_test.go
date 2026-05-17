//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/service"
)

func TestE2E_CancelRunPending(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	owner, _ := h.Auth.Register(ctx, "c1@e2e.test", "O", "pwpw1234")
	w, _ := h.Workspace.Create(ctx, owner.ID, "WS", "ws-c1")
	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	d := h.StartDaemon(ctx, "d", scriptReplyOnce("never"), tok)

	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	// Stop daemon so it cannot claim the upcoming run.
	d.Stop()
	// Brief pause so the daemon's poll goroutine has truly exited.
	time.Sleep(300 * time.Millisecond)

	ag, _ := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "c", Name: "C",
	})
	p, _ := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	_, runs, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@c hi", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	all, _ := h.Run.ListByCard(ctx, card.ID)
	require.Equal(t, "pending", all[0].Status)

	_, _, err = h.Task.CancelActiveRun(ctx, owner.ID, card.ID)
	require.NoError(t, err)

	all, _ = h.Run.ListByCard(ctx, card.ID)
	require.Equal(t, "canceled", all[0].Status)
}

func TestE2E_CancelRunRunning(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	owner, _ := h.Auth.Register(ctx, "c2@e2e.test", "O", "pwpw1234")
	w, _ := h.Workspace.Create(ctx, owner.ID, "WS", "ws-c2")
	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	h.StartDaemon(ctx, "d", scriptSleepThenReply(10*time.Second, "won't"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, _ := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "c", Name: "C",
	})
	p, _ := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	_, _, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@c hi", []string{ag.ID.String()})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && (all[0].Status == "claimed" || all[0].Status == "running")
	}, 5*time.Second, 100*time.Millisecond)

	_, _, err = h.Task.CancelActiveRun(ctx, owner.ID, card.ID)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return all[0].Status == "canceled"
	}, 5*time.Second, 100*time.Millisecond)
}

func TestE2E_CancelRunAwaitingApproval(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	owner, _ := h.Auth.Register(ctx, "c3@e2e.test", "O", "pwpw1234")
	w, _ := h.Workspace.Create(ctx, owner.ID, "WS", "ws-c3")
	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	script := scriptRequestApproval("Bash", "ls", []backend.Event{
		{Type: "assistant_text", Payload: []byte(`{"text":"after"}`)},
	})
	h.StartDaemon(ctx, "d", script, tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, _ := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "c", Name: "C",
	})
	p, _ := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	_, _, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@c go", []string{ag.ID.String()})
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && all[0].Status == "awaiting_approval"
	}, 10*time.Second, 100*time.Millisecond)

	_, _, err = h.Task.CancelActiveRun(ctx, owner.ID, card.ID)
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return all[0].Status == "canceled"
	}, 5*time.Second, 100*time.Millisecond)
}
