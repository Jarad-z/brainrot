//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
)

func TestE2E_RunFailure(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	owner, _ := h.Auth.Register(ctx, "f@e2e.test", "O", "pwpw1234")
	w, _ := h.Workspace.Create(ctx, owner.ID, "WS", "ws-f")
	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)

	h.StartDaemonWithFactory(ctx, "d", scriptFailFactory("kaboom"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "f", Name: "F",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)
	_, runs, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@f boom", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && all[0].Status == "failed"
	}, 10*time.Second, 200*time.Millisecond)

	all, _ := h.Run.ListByCard(ctx, card.ID)
	require.True(t, all[0].Error.Valid, "run.error must be populated on failure")
	require.NotEmpty(t, all[0].Error.String, "run.error must be non-empty")
	require.Contains(t, all[0].Error.String, "kaboom", "error should propagate the deliberate failure message")
}
