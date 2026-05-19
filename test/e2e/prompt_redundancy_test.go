//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/service"
)

// recordingBackend wraps a scripted fake-style replay and records the
// `backend.Task` passed to each Execute call, exposing a SessionID()
// method so the daemon writes the session_id back to the server on
// run completion (mirroring the real claude.Backend interface).
//
// We deliberately do NOT reuse fake.Fake because:
//  1. fake.Fake has no SessionID() method, so the server never sees the
//     session_id emitted in the system event and the second run starts
//     with SessionID="" — defeating the resume test.
//  2. We need to capture the task passed to Execute. The factory only
//     sees the task at construction time, but Execute receives the same
//     task (see runner.go) — recording inside Execute is the simplest
//     option that survives any future refactor of when the factory runs.
type recordingBackend struct {
	script []backend.Event
	rec    *taskRecorder
}

type taskRecorder struct {
	mu        sync.Mutex
	tasks     []backend.Task
	sessionID string
}

func (r *taskRecorder) record(t backend.Task) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tasks = append(r.tasks, t)
}

func (r *taskRecorder) snapshot() []backend.Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]backend.Task, len(r.tasks))
	copy(out, r.tasks)
	return out
}

func (b *recordingBackend) Execute(ctx context.Context, workdir string, task backend.Task, onEvent func(backend.Event)) error {
	b.rec.record(task)
	for _, ev := range b.script {
		if ev.Type == "system" {
			// Parse session_id so we can echo it back via SessionID().
			var p struct {
				SessionID string `json:"session_id"`
			}
			_ = json.Unmarshal(ev.Payload, &p)
			if p.SessionID != "" {
				b.rec.mu.Lock()
				b.rec.sessionID = p.SessionID
				b.rec.mu.Unlock()
			}
		}
		if ev.DelayMs > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(ev.DelayMs) * time.Millisecond):
			}
		}
		onEvent(ev)
	}
	return nil
}

func (b *recordingBackend) WriteApproval(string, backend.ApprovalDecision) {}

// SessionID implements the optional interface checked by daemon/runner.go
// so the daemon reports session_id back to the server on Complete.
func (b *recordingBackend) SessionID() string {
	b.rec.mu.Lock()
	defer b.rec.mu.Unlock()
	return b.rec.sessionID
}

// TestE2E_HistoryNotRetransmittedOnResume drives two @mentions at the same
// (card, agent) and asserts the resume contract end-to-end:
//
//  1. First Execute call receives task.SessionID == "" (fresh session).
//  2. Second Execute call receives task.SessionID != "" — the session_id
//     persisted from run 1's `system` event. This is the load-bearing
//     signal claude.buildPrompt uses to skip the history block
//     (see internal/daemon/backend/claude/build_prompt_test.go).
//
// The history-omission logic itself is a pure function and is covered
// by unit tests in build_prompt_test.go. What this test guarantees is
// that the SessionID actually propagates: card → server → daemon →
// backend.Task, so buildPrompt's resume branch is reachable in
// production.
func TestE2E_HistoryNotRetransmittedOnResume(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "pr@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-pr")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)

	rec := &taskRecorder{}
	factory := func(_ backend.Task) backend.Backend {
		return &recordingBackend{script: scriptReplyOnce("ok"), rec: rec}
	}
	h.StartDaemonWithFactory(ctx, "d", factory, tok)

	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "pr", Name: "PR",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// First mention — fresh session, no resume yet.
	_, _, err = h.Message.AppendUser(ctx, owner.ID, card.ID, "@pr hi1",
		[]string{ag.ID.String()})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) >= 1 && all[0].Status == "done"
	}, 10*time.Second, 100*time.Millisecond)

	// Second mention on same (card, agent) — should resume.
	_, _, err = h.Message.AppendUser(ctx, owner.ID, card.ID, "@pr hi2",
		[]string{ag.ID.String()})
	require.NoError(t, err)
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

	// Assert: two Execute calls captured, and the second one was
	// invoked with a non-empty SessionID — the end-to-end resume signal.
	require.Eventually(t, func() bool {
		return len(rec.snapshot()) >= 2
	}, 5*time.Second, 100*time.Millisecond, "expected two Execute calls recorded")

	tasks := rec.snapshot()
	require.Len(t, tasks, 2, "exactly two Execute calls expected")
	require.Empty(t, tasks[0].SessionID,
		"first run should be a fresh session (SessionID empty)")
	require.NotEmpty(t, tasks[1].SessionID,
		"second run must receive the resume SessionID end-to-end; "+
			"claude.buildPrompt relies on this to omit the history block")

	// runner.go now wires ClaimedTask.History through to backend.Task
	// (see toBackendHistory in internal/daemon/runner.go). The server
	// always sends recent history in the claim payload — so on resume
	// the daemon DOES receive a non-empty History slice. The contract
	// that makes the resume cheap is enforced inside claude.buildPrompt:
	// when SessionID != "" it skips rendering the history block,
	// regardless of how many messages are in Task.History.
	//
	// We therefore assert the live contract is SessionID-driven (above)
	// and just sanity-check that history IS being plumbed through on
	// resume — a regression to "History always nil" would silently
	// strip context from the fresh-session branch and is worth catching.
	require.NotEmpty(t, tasks[1].History,
		"second run's task.History should be populated end-to-end; "+
			"buildPrompt skips it via the SessionID!=\"\" guard, but "+
			"the wire-level plumbing must still deliver it (so the "+
			"fresh-session branch keeps working)")
}
