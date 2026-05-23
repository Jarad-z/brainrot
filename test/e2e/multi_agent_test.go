//go:build e2e

package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
)

// TestE2E_MultiAgentMention verifies that two agents tied to distinct runtimes
// can each independently claim, execute, and complete a run on their respective
// cards.
//
// NOTE — per-(workspace, user) runtime uniqueness:
// agent_runtime has a unique partial index on (workspace_id, user_id) where
// revoked=false. Each member runs exactly one daemon per workspace; agents
// belong to whichever user owns the runtime they were published on. To
// exercise two independent runtimes in the same workspace, this test invites
// a second member (editor) and has each member register their own daemon.
//
// NOTE — card-level uniqueness constraint:
// The DB has a partial unique index on agent_task_queue(task_card_id) WHERE
// status IN ('pending','claimed','running','awaiting_approval'). This means only
// one active run is allowed per card at a time. A single AppendUser call that
// mentions two agents therefore only enqueues the first agent; the second hits
// ON CONFLICT DO NOTHING. To exercise two independent runtimes simultaneously,
// we use two separate cards — one per agent — so both runs are active at the
// same time and each daemon can claim its own run concurrently.
func TestE2E_MultiAgentMention(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "ma-o@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	editor, err := h.Auth.Register(ctx, "ma-e@e2e.test", "E", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-ma")
	require.NoError(t, err)
	require.NoError(t, h.Workspace.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	// Two install tokens — one per member → two daemons → two runtimes
	// (one per user, both in the same workspace).
	tok1, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)
	tok2, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, editor.ID, time.Hour)
	require.NoError(t, err)
	h.StartDaemon(ctx, "d1", scriptReplyOnce("alpha-reply"), tok1)
	h.StartDaemon(ctx, "d2", scriptReplyOnce("beta-reply"), tok2)

	// Wait until both runtimes are online.
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		online := 0
		for _, r := range rs {
			if r.Online {
				online++
			}
		}
		return online == 2
	}, 10*time.Second, 200*time.Millisecond)
	rts, err := h.Runtime.ListByWorkspace(ctx, w.ID)
	require.NoError(t, err)
	require.Len(t, rts, 2)

	// Map runtimes to the user that owns each so we can publish each agent on
	// the correct (caller, runtime) pair — the new self-only RBAC requires
	// caller == runtime.user_id.
	var ownerRuntime, editorRuntime = rts[0], rts[1]
	if ownerRuntime.UserID != owner.ID {
		ownerRuntime, editorRuntime = rts[1], rts[0]
	}

	// Two agents — one per (user, runtime). owner publishes alpha on their own
	// machine, editor publishes beta on theirs.
	agA, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: ownerRuntime.ID, Handle: "alpha", Name: "A",
	})
	require.NoError(t, err)
	agB, err := h.Agent.Create(ctx, editor.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: editorRuntime.ID, Handle: "beta", Name: "B",
	})
	require.NoError(t, err)

	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)

	// Two separate cards — one per agent.
	// The DB partial unique index on agent_task_queue(task_card_id) allows only
	// one active run per card, so we need distinct cards to have both runs active
	// simultaneously across the two runtimes.
	cardA, err := h.Task.Create(ctx, owner.ID, p.ID, "TA", "", 0)
	require.NoError(t, err)
	cardB, err := h.Task.Create(ctx, owner.ID, p.ID, "TB", "", 0)
	require.NoError(t, err)

	// Mention agA on cardA, agB on cardB — one run enqueued per message.
	_, runsA, err := h.Message.AppendUser(ctx, owner.ID, cardA.ID,
		"@alpha go", []string{agA.ID.String()})
	require.NoError(t, err)
	require.Len(t, runsA, 1, "expected exactly one enqueued run for agA on cardA")

	_, runsB, err := h.Message.AppendUser(ctx, owner.ID, cardB.ID,
		"@beta go", []string{agB.ID.String()})
	require.NoError(t, err)
	require.Len(t, runsB, 1, "expected exactly one enqueued run for agB on cardB")

	// Both runs reach done independently.
	require.Eventually(t, func() bool {
		allA, _ := h.Run.ListByCard(ctx, cardA.ID)
		allB, _ := h.Run.ListByCard(ctx, cardB.ID)
		if len(allA) == 0 || len(allB) == 0 {
			return false
		}
		return allA[0].Status == "done" && allB[0].Status == "done"
	}, 20*time.Second, 200*time.Millisecond)

	// agA authored a reply on cardA.
	msgsA, err := h.Message.ListByCard(ctx, owner.ID, cardA.ID)
	require.NoError(t, err)
	var aReplySeen bool
	for _, m := range msgsA {
		if m.Role == "agent" && m.AuthorAgentID != nil && *m.AuthorAgentID == agA.ID {
			aReplySeen = true
		}
	}
	require.True(t, aReplySeen, "agent A reply missing from cardA message list")

	// agB authored a reply on cardB.
	msgsB, err := h.Message.ListByCard(ctx, owner.ID, cardB.ID)
	require.NoError(t, err)
	var bReplySeen bool
	for _, m := range msgsB {
		if m.Role == "agent" && m.AuthorAgentID != nil && *m.AuthorAgentID == agB.ID {
			bReplySeen = true
		}
	}
	require.True(t, bReplySeen, "agent B reply missing from cardB message list")
}
