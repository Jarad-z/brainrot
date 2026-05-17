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

func TestE2E_HappyPath(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "e2e@x", "E2E", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-e2e")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)

	script := []backend.Event{
		{Type: "system", Payload: []byte(`{"session_id":"sess1"}`)},
		{Type: "assistant_text", Payload: []byte(`{"text":"hi"}`)},
	}
	_ = h.StartDaemon(ctx, "e2e-daemon", script, tok)

	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 20*time.Second, 100*time.Millisecond)

	rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
	rt := rs[0]

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "writer", Name: "W",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T1", "", 0)
	require.NoError(t, err)

	_, runs, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@writer hi", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		if len(all) == 0 {
			return false
		}
		return all[0].Status == "done"
	}, 20*time.Second, 100*time.Millisecond)

	msgs, _ := h.Message.ListByCard(ctx, owner.ID, card.ID)
	var agentMsgs int
	for _, m := range msgs {
		if m.Role == "agent" {
			agentMsgs++
		}
	}
	require.GreaterOrEqual(t, agentMsgs, 1)
}
