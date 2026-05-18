//go:build e2e

package e2e

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
)

// TestE2E_WorkdirPathPerCardAgent verifies the new per-(card, agent) workdir
// path: same card + same agent across multiple runs lives in
// <root>/<cardShort>/<agentShort>/workdir.
func TestE2E_WorkdirPathPerCardAgent(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "wd@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-wd")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)
	handle := h.StartDaemon(ctx, "d", scriptReplyOnce("ok"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "wd", Name: "WD",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// First run
	_, runs1, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@wd hi1",
		[]string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && all[0].Status == "done"
	}, 10*time.Second, 100*time.Millisecond)

	// Second run on same (card, agent) — should reuse the workdir
	_, runs2, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@wd hi2",
		[]string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 1)
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		done := 0
		for _, r := range all {
			if r.Status == "done" {
				done++
			}
		}
		return done >= 2
	}, 10*time.Second, 100*time.Millisecond)

	// Verify path layout: <root>/<cardShort>/<agentShort>/workdir exists
	wdRoot := handle.D.Cfg.WorkdirRoot
	cardShort := card.ID.String()[:8]
	agentShort := ag.ID.String()[:8]
	expected := filepath.Join(wdRoot, cardShort, agentShort, "workdir")
	require.DirExistsf(t, expected, "expected per-(card,agent) workdir at %s", expected)
}
