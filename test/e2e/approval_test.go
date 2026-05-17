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

func TestE2E_ApprovalApproved(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	owner, _ := h.Auth.Register(ctx, "ap-e2e@x", "A", "pwpw1234")
	w, _ := h.Workspace.Create(ctx, owner.ID, "WS", "ws-ap")
	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)

	script := []backend.Event{
		{Type: "system", Payload: []byte(`{"session_id":"s"}`)},
		{Type: "permission_request", Payload: []byte(`{"tool_name":"Bash","tool_use_id":"tu","input":{"command":"ls"}}`)},
		{Type: "assistant_text", Payload: []byte(`{"text":"done"}`)},
	}
	_ = h.StartDaemon(ctx, "ap-daemon", script, tok)

	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 20*time.Second, 100*time.Millisecond)
	rt, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
	ag, _ := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt[0].ID, Handle: "ap", Name: "A",
	})
	p, _ := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	_, _, _ = h.Message.AppendUser(ctx, owner.ID, card.ID, "@ap go", []string{ag.ID.String()})

	var approvalID string
	require.Eventually(t, func() bool {
		all, _ := h.Approval.ListByCard(ctx, card.ID)
		for _, a := range all {
			if a.Status == "pending" {
				approvalID = a.ID.String()
				return true
			}
		}
		return false
	}, 20*time.Second, 100*time.Millisecond)

	_, err := h.Approval.Decide(ctx, mustUUID(approvalID), owner.ID, "approved", "")
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && all[0].Status == "done"
	}, 20*time.Second, 100*time.Millisecond)
}
