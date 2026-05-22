//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon"
	"github.com/zhangtema/brainrot/internal/service"
)

// NOTE: The MarkRuntimesStale SQL query uses a hardcoded INTERVAL '60 seconds'
// staleness threshold (pkg/db/queries/runtimes.sql). The harness sweeper runs
// every 100 ms, but a runtime won't go offline until 60 s after its last
// heartbeat. Tests that wait for offline detection therefore need at least ~65 s
// of headroom. The overall test timeouts are set accordingly.

func TestE2E_DaemonRegistration(t *testing.T) {
	h := newHarness(t)
	// 90 s total: 5 s for online + 65 s for offline + headroom.
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "owner@dr", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-dr")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)

	// First daemon registers and comes online.
	d := h.StartDaemon(ctx, "d1", scriptReplyOnce("hi"), tok)
	require.NotNil(t, d)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond, "daemon did not come online")

	// Reusing the same install token must fail: it was consumed on first Register.
	cfgPath := t.TempDir() + "/d2.yaml"
	err = daemon.Register(ctx, cfgPath, h.Server.URL, tok, "d2", "")
	require.Error(t, err, "second Register with same install token must fail")

	// Stop the daemon. Its heartbeats cease; after the 60 s SQL staleness
	// window + a sweeper tick the runtime is marked online=false.
	d.Stop()
	// The 70 s timeout is driven by the hardcoded INTERVAL '60 seconds' in
	// MarkRuntimesStale. Making this configurable would be a useful future improvement.
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && !rs[0].Online
	}, 70*time.Second, 500*time.Millisecond,
		"runtime did not go offline after daemon stopped (60 s SQL staleness window)")
}

func TestE2E_DaemonOfflineThenDrain(t *testing.T) {
	h := newHarness(t)
	// 180 s total: 5 s online + 70 s offline + 30 s drain + headroom.
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "owner@off", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-off")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)

	// Start daemon, capture runtime row, then stop it.
	d := h.StartDaemon(ctx, "off-daemon", scriptReplyOnce("hello"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond, "daemon did not come online")

	rts, err := h.Runtime.ListByWorkspace(ctx, w.ID)
	require.NoError(t, err)
	rt := rts[0]

	d.Stop()
	// Wait for the 60 s SQL staleness window to pass and the sweeper to flip online=false.
	// The 70 s timeout is driven by the hardcoded INTERVAL '60 seconds' in MarkRuntimesStale.
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && !rs[0].Online
	}, 70*time.Second, 500*time.Millisecond,
		"runtime did not go offline after daemon stopped (60 s SQL staleness window)")

	// Create agent, project, and task card.
	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "off", Name: "Off",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// @mention while daemon is offline — message accepted, run pending.
	_, runs, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@off hi", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	all, err := h.Run.ListByCard(ctx, card.ID)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, "pending", all[0].Status)

	// Restart daemon — it reconnects with the same runtime ID and drains the pending run.
	d2 := h.RestartDaemon(ctx, d, scriptReplyOnce("hello"))
	require.NotNil(t, d2)

	// Allow up to 30 s for the daemon to poll, claim, and complete the run.
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) == 1 && all[0].Status == "done"
	}, 30*time.Second, 200*time.Millisecond, "pending run was not drained after daemon restart")
}

func TestDaemon_WSDisconnect_FlipsOfflineImmediately(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "ws-off@x", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "W", "ws-off")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	require.NoError(t, err)
	d := h.StartDaemon(ctx, "d1", nil, tok)
	require.NotNil(t, d)

	// Online comes from WS connect now, not heartbeat: should flip in <1s.
	require.Eventually(t, func() bool {
		rows, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rows) == 1 && rows[0].Online
	}, 5*time.Second, 50*time.Millisecond, "runtime did not flip online via WS connect")

	d.Stop()

	// WS disconnect should flip offline immediately (not wait 60s for sweeper).
	require.Eventually(t, func() bool {
		rows, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rows) == 1 && !rows[0].Online
	}, 5*time.Second, 50*time.Millisecond, "runtime did not flip offline on WS disconnect")
}
