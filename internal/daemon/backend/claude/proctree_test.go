//go:build windows

package claude

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// pingRunning reports whether any PING.EXE process is alive (our grandchild).
func pingRunning(t *testing.T) bool {
	t.Helper()
	out, _ := exec.Command("tasklist", "/FI", "IMAGENAME eq PING.EXE", "/NH").CombinedOutput()
	return strings.Contains(strings.ToUpper(string(out)), "PING.EXE")
}

// TestProcessKiller_KillsGrandchild verifies the Job-Object killer reaps the
// whole tree, not just the direct child. cmd.exe (direct child) spawns ping
// (grandchild, a sleep loop). After kill() the grandchild must be gone — which
// is exactly what the bug failed to do (orphan tool process kept the workdir
// locked). Without the job object, exec's default kill would leave ping alive.
func TestProcessKiller_KillsGrandchild(t *testing.T) {
	// Make sure we're not confused by a pre-existing ping from elsewhere.
	if pingRunning(t) {
		t.Skip("a PING.EXE is already running on this host; skip to avoid a false signal")
	}

	cmd := exec.Command("cmd.exe", "/c", "ping -n 60 127.0.0.1 > NUL")
	configureProcAttr(cmd)
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	killer := newProcessKiller()
	require.NoError(t, killer.assign(cmd))

	// Wait for the grandchild ping to come up.
	require.Eventually(t, func() bool { return pingRunning(t) }, 3*time.Second, 100*time.Millisecond,
		"ping grandchild should start")

	killer.kill()

	require.Eventually(t, func() bool { return !pingRunning(t) }, 4*time.Second, 100*time.Millisecond,
		"ping grandchild must be killed by the job-object teardown")
}
