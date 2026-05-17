//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
)

func TestE2E_BrowserWS_OrderingAndScope(t *testing.T) {
	h := newHarness(t)
	api := newAPI(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// User A — register via HTTP so we can grab a token for the WS client.
	tokA := api.Login("a@ws.test", "A", "pwpw1234")

	// Look up userA via /me so we have a service-level UserID for service calls.
	stA, bodyA := api.WithToken(tokA).Get("/api/v1/me")
	require.Equal(t, 200, stA)
	userA := mustID(t, bodyA)

	// User B via service.
	userBObj, err := h.Auth.Register(ctx, "b@ws.test", "B", "pwpw1234")
	require.NoError(t, err)
	userB := userBObj.ID

	// Workspace + add B as editor.
	w, err := h.Workspace.Create(ctx, userA, "WS", "ws-order")
	require.NoError(t, err)
	require.NoError(t, h.Workspace.AddMember(ctx, w.ID, userA, userB, "editor"))

	// Daemon.
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, userA, time.Hour)
	require.NoError(t, err)
	h.StartDaemon(ctx, "d", scriptReplyOnce("hello"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, userA, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "h", Name: "H",
	})
	require.NoError(t, err)

	p, err := h.Project.Create(ctx, userA, w.ID, "P", "")
	require.NoError(t, err)
	t1, err := h.Task.Create(ctx, userA, p.ID, "T1", "", 0)
	require.NoError(t, err)
	t2, err := h.Task.Create(ctx, userA, p.ID, "T2", "", 1)
	require.NoError(t, err)

	// User A's WS — subscribe to T1 only.
	wsA := h.BrowserWS(t, tokA)
	wsA.Subscribe("task", t1.ID)
	// Race mitigation: ensure the server has processed the subscribe before
	// publishing events targeting T1.
	// TODO: replace sleep with a sync mechanism.
	time.Sleep(100 * time.Millisecond)

	// User B mentions agent in T1.
	_, _, err = h.Message.AppendUser(ctx, userB, t1.ID, "@h go", []string{ag.ID.String()})
	require.NoError(t, err)

	// Expect ordered events on T1.
	wsA.Expect(events.MessageAppended, "task", t1.ID, 3*time.Second) // user msg
	wsA.Expect(events.MessageAppended, "task", t1.ID, 5*time.Second) // agent msg
	ev := wsA.Expect(events.RunCompleted, "task", t1.ID, 5*time.Second)
	require.Equal(t, "done", ev.Payload["status"], "run.completed payload status")

	// User B mentions agent in T2 — A is NOT subscribed, must not receive.
	_, _, err = h.Message.AppendUser(ctx, userB, t2.ID, "@h go", []string{ag.ID.String()})
	require.NoError(t, err)
	wsA.MustNotReceive("task", t2.ID, 1500*time.Millisecond)
}
