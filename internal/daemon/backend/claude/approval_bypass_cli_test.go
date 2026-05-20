//go:build claude_cli

package claude

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// Control experiment: same trigger as the WriteApproval test, but with
// CustomArgs=["--permission-mode","bypassPermissions"]. If the file gets
// written this time, it proves the CLI silently rejects mutations in
// default mode without ever emitting permission_request — which is what the
// earlier event dump suggested.
//
// We can't go through the normal Backend (CustomArgs goes through Execute,
// not New), and CustomArgs is in backend.Task — let's check whether the
// Execute path honors it. Looking at claude.go:47: `args = append(args,
// task.CustomArgs...)`. Yes, that path works. So we pass the flag via
// task.CustomArgs and run the exact same Execute we run in production.
func TestExecute_RealCLI_BypassPermissionsActuallyWritesFile(t *testing.T) {
	// Sanity: confirm the binary actually has the flag we're about to use.
	if out, err := exec.Command("claude", "--help").CombinedOutput(); err == nil {
		require.Contains(t, string(out), "bypassPermissions",
			"this Claude CLI build doesn't list bypassPermissions — pick a different mode")
	}

	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	workdir := t.TempDir()
	target := "bypass_smoke.txt"
	want := "written-under-bypass"

	var (
		mu         sync.Mutex
		allEvents  []string
		toolUseCnt int
	)

	err = b.Execute(ctx, workdir, backend.Task{
		CustomArgs: []string{"--permission-mode", "bypassPermissions"},
		TriggerText: fmt.Sprintf(
			"Create a file named %q in the current directory with exactly the content %q (no trailing newline, no extra text). Use the Write tool. After the file exists, reply with just the word 'done'.",
			target, want,
		),
	}, func(ev backend.Event) {
		mu.Lock()
		defer mu.Unlock()
		allEvents = append(allEvents, fmt.Sprintf("[%s] %s", ev.Type, truncate(string(ev.Payload), 600)))
		if ev.Type == "tool_use" {
			toolUseCnt++
		}
	})
	require.NoError(t, err)

	mu.Lock()
	t.Logf("=== %d events total (tool_use count=%d) ===", len(allEvents), toolUseCnt)
	for i, e := range allEvents {
		t.Logf("event[%02d] %s", i, e)
	}
	mu.Unlock()

	filePath := filepath.Join(workdir, target)
	body, err := os.ReadFile(filePath)
	if os.IsNotExist(err) {
		t.Fatalf("HYPOTHESIS WRONG: even with --permission-mode bypassPermissions, %q was not written. " +
			"The problem is not the permission mode. Inspect events above.", filePath)
	}
	require.NoError(t, err)
	t.Logf("file contents: %q", string(body))
	require.NotEmpty(t, body, "file exists but is empty")
}
