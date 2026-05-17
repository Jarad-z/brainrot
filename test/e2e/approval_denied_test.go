//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/service"
)

func TestE2E_ApprovalDenied(t *testing.T) {
	h := newHarness(t)
	api := newAPI(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	ownerTok := api.Login("od@e2e.test", "Owner", "pwpw1234")
	viewerTok := api.Login("vd@e2e.test", "Viewer", "pwpw1234")

	stO, bodyO := api.WithToken(ownerTok).Get("/api/v1/me")
	require.Equal(t, 200, stO)
	ownerID := mustID(t, bodyO)
	stV, bodyV := api.WithToken(viewerTok).Get("/api/v1/me")
	require.Equal(t, 200, stV)
	viewerID := mustID(t, bodyV)

	w, err := h.Workspace.Create(ctx, ownerID, "WS", "ws-deny")
	require.NoError(t, err)
	require.NoError(t, h.Workspace.AddMember(ctx, w.ID, ownerID, viewerID, "viewer"))

	tok, _, _ := h.Runtime.IssueInstallToken(ctx, w.ID, ownerID, time.Hour)

	// Script: request approval, then continue with an assistant_text (which plays
	// regardless of approve/deny because fake.Fake doesn't branch on decision).
	script := scriptRequestApproval("Bash", "ls", []backend.Event{
		{Type: "assistant_text", Payload: []byte(`{"text":"after"}`)},
	})
	h.StartDaemon(ctx, "d", script, tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, ownerID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "d", Name: "D",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, ownerID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, ownerID, p.ID, "T", "", 0)
	require.NoError(t, err)

	_, _, err = h.Message.AppendUser(ctx, ownerID, card.ID, "@d go", []string{ag.ID.String()})
	require.NoError(t, err)

	// Wait for the approval to land.
	var approvalID uuid.UUID
	require.Eventually(t, func() bool {
		all, _ := h.Approval.ListByCard(ctx, card.ID)
		for _, a := range all {
			if a.Status == "pending" {
				approvalID = a.ID
				return true
			}
		}
		return false
	}, 10*time.Second, 100*time.Millisecond)

	// Viewer attempts to decide → 400 with "forbidden" in body (handler maps
	// all service errors to 400; ErrForbidden.Error() == "forbidden").
	st, body := api.WithToken(viewerTok).Post(
		"/api/v1/approvals/"+approvalID.String()+"/decide",
		map[string]string{"decision": "denied", "note": "no"},
	)
	require.Equal(t, 400, st, "viewer decide must fail")
	require.Contains(t, strings.ToLower(string(body)), "forbidden")

	// Owner denies via HTTP — 200 with the updated approval row.
	st, body = api.WithToken(ownerTok).Post(
		"/api/v1/approvals/"+approvalID.String()+"/decide",
		map[string]string{"decision": "denied", "note": "nope"},
	)
	require.Equalf(t, 200, st, "owner deny body=%s", string(body))

	var row struct {
		ID           uuid.UUID  `json:"id"`
		Status       string     `json:"status"`
		DecidedBy    *uuid.UUID `json:"decided_by"`
		DecisionNote *string    `json:"decision_note"`
	}
	require.NoError(t, json.Unmarshal(body, &row))
	require.Equal(t, "denied", row.Status)
	require.NotNil(t, row.DecidedBy)
	require.Equal(t, ownerID, *row.DecidedBy)
	require.NotNil(t, row.DecisionNote, "decision_note should be set")
	require.Equal(t, "nope", *row.DecisionNote)

	// Run reaches a terminal state (done or failed). With fake.Fake the script
	// plays through, so 'done' is expected.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		if len(all) == 0 {
			return false
		}
		s := all[0].Status
		return s == "done" || s == "failed"
	}, 15*time.Second, 200*time.Millisecond)
}
