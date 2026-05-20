//go:build claude_cli

package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// Investigation: is WriteApproval dead code?
//
// Background: Execute() spawns a goroutine that writes the user message and
// then immediately Close()s stdin and sets c.stdin = nil. WriteApproval bails
// at `if c.stdin == nil { return }`. If this race always loses, every
// permission_request the CLI emits goes unanswered, and the run hangs/fails.
//
// This test forces a permission_request by asking the model to write a file,
// then approves it via WriteApproval, and verifies:
//
//	1. WriteApproval was called by daemon-side logic (callback fired)
//	2. The file Claude was supposed to write actually exists afterward
//	3. Execute returns without ctx-timeout
//
// Failure mode if WriteApproval is dead:
//   - WriteApproval enters with c.stdin == nil → return → no bytes written
//   - Claude CLI waits forever for permission_response
//   - Context times out → Execute returns ctx.DeadlineExceeded
//   - file does not exist
func TestExecute_RealCLI_WriteApprovalDeliversToStdin(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	workdir := t.TempDir()
	target := "approval_smoke.txt"
	want := "approved-by-WriteApproval"

	var (
		mu              sync.Mutex
		sawPermReq      bool
		permReqToolName string
		approveCalled   bool
		approveErr      error
		toolResults     []string
		allEvents       []string
	)

	approveOnce := sync.Once{}

	err = b.Execute(ctx, workdir, backend.Task{
		// No skills. Plain trigger that forces a Write tool call.
		TriggerText: fmt.Sprintf(
			"Create a file named %q in the current directory with exactly the content %q (no trailing newline, no extra text). Use the Write tool. After the file exists, reply with just the word 'done'.",
			target, want,
		),
	}, func(ev backend.Event) {
		mu.Lock()
		allEvents = append(allEvents, fmt.Sprintf("[%s] %s", ev.Type, truncate(string(ev.Payload), 600)))
		mu.Unlock()

		switch ev.Type {
		case "permission_request":
			var p struct {
				ToolName  string `json:"tool_name"`
				ToolUseID string `json:"tool_use_id"`
			}
			_ = json.Unmarshal(ev.Payload, &p)
			mu.Lock()
			sawPermReq = true
			permReqToolName = p.ToolName
			mu.Unlock()
			// Approve in a goroutine so we don't deadlock the stdout reader.
			approveOnce.Do(func() {
				go func() {
					b.WriteApproval(p.ToolUseID, backend.ApprovalApproved)
					mu.Lock()
					approveCalled = true
					mu.Unlock()
				}()
			})
		case "tool_result":
			mu.Lock()
			toolResults = append(toolResults, string(ev.Payload))
			mu.Unlock()
		}
	})

	// Dump everything we saw, regardless of outcome — this is a diagnostic test.
	mu.Lock()
	t.Logf("=== sawPermReq=%v toolName=%q approveCalled=%v approveErr=%v ===",
		sawPermReq, permReqToolName, approveCalled, approveErr)
	t.Logf("=== Execute returned err=%v ===", err)
	t.Logf("=== %d events total ===", len(allEvents))
	for i, e := range allEvents {
		t.Logf("event[%02d] %s", i, e)
	}
	t.Logf("=== %d tool_result events ===", len(toolResults))
	for i, tr := range toolResults {
		t.Logf("tool_result[%d]: %s", i, truncate(tr, 800))
	}
	mu.Unlock()

	// If Execute itself didn't return cleanly, surface that first.
	require.NoError(t, err, "Execute should return without ctx-timeout if WriteApproval works")

	// Diagnostic outcome — these are the four states we care about:
	switch {
	case !sawPermReq:
		// CLI never asked. Either permission mode lets Write through silently,
		// or the model used a different tool. Test is inconclusive about
		// WriteApproval — surface as skip-style log.
		t.Logf("INCONCLUSIVE: CLI did not emit permission_request; cannot exercise WriteApproval. " +
			"Inspect events above to find the tool the model actually used.")
		return
	case sawPermReq && !approveCalled:
		t.Fatalf("saw permission_request but WriteApproval goroutine never recorded as called — internal bug in test")
	}

	// We saw a permission_request AND we called WriteApproval. The remaining
	// question is: did the bytes actually reach Claude's stdin?
	filePath := filepath.Join(workdir, target)
	_, statErr := os.Stat(filePath)

	if os.IsNotExist(statErr) {
		// Smoking gun: approval was sent but file never got written. Most
		// likely WriteApproval bailed at `if c.stdin == nil` and Claude
		// never got the green light.
		t.Fatalf("DEAD CODE CONFIRMED: WriteApproval was called, but %q does not exist — "+
			"the approval bytes never reached Claude's stdin (likely because c.stdin was already closed). "+
			"See event dump above.", filePath)
	}
	require.NoError(t, statErr)

	got, err := os.ReadFile(filePath)
	require.NoError(t, err)
	t.Logf("file contents: %q", string(got))
	// Content check is loose — the model may add a newline or quote chars
	// despite instructions. The existence + non-empty is what proves the
	// approval round-trip worked.
	require.NotEmpty(t, got)
}
