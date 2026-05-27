//go:build claude_cli

package claude

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

func TestExecute_RealClaudeEmitsAssistantText(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	saw := false
	err = b.Execute(ctx, t.TempDir(), backend.Task{TriggerText: "Say hi in one word."}, func(e backend.Event) {
		if e.Type == "assistant_text" && strings.Contains(string(e.Payload), "text") {
			saw = true
		}
	})
	require.NoError(t, err)
	require.True(t, saw)
}

// TestExecute_ResumeMatchesPriorSession is the P0 verification from
// docs/prompt-redundancy-tradeoffs.md §3: run twice in the SAME workdir
// (mirroring per-(card, agent) reuse) and check whether passing the first
// run's session_id as --resume produces a matching actual_session in run 2.
//
// Look at the daemon log line emitted by claude.go:
//
//	claude session: requested_resume=... actual_session=... match=true|false
//
// match=true on run 2 → --resume is working under per-card-workdir.
// match=false on run 2 → cwd/HOME stable but Claude CLI still starts a fresh
// session (e.g. jsonl path mismatch, --resume semantics drift).
func TestExecute_ResumeMatchesPriorSession(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	workdir := t.TempDir()
	sessionID := uuid.NewString()

	err = b.Execute(ctx, workdir, backend.Task{
		SessionID:   sessionID,
		TriggerText: "Remember the number 42. Reply with one word.",
	}, func(e backend.Event) {})
	require.NoError(t, err)
	t.Logf("first run session_id=%s", sessionID)

	err = b.Execute(ctx, workdir, backend.Task{
		SessionID:   sessionID,
		TriggerText: "What number did I ask you to remember? Reply with one word.",
	}, func(e backend.Event) {})
	require.NoError(t, err)
	t.Logf("second run session_id=%s (resumed)", sessionID)
}
