package claude

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// TestExecute_RefusesBannedEnvKey proves SEC-4 defense-in-depth: a snapshot
// carrying a banned env key (e.g. PATH) makes the daemon refuse the run rather
// than merge it into the spawned claude env. Validation runs before any binary
// resolution, so a Backend with no real claude on disk is fine — if validation
// passed we'd reach cmd.Start() and get a different (exec) error; instead we
// must get the snapshot-validation error.
func TestExecute_RefusesBannedEnvKey(t *testing.T) {
	b := &Backend{BinaryPath: "/nonexistent/claude", stderrTail: NewStderrTail(1024)}
	var sawEvent bool
	err := b.Execute(context.Background(), t.TempDir(), backend.Task{
		TriggerText: "hi",
		CustomEnv:   map[string]string{"PATH": "/evil"},
	}, func(backend.Event) { sawEvent = true })
	require.Error(t, err)
	require.Contains(t, err.Error(), "custom_env")
	require.Contains(t, err.Error(), "PATH")
	require.False(t, sawEvent, "no claude subprocess should be spawned when validation fails")
}

// TestExecute_RefusesNonAllowlistedEnvKey proves a key outside the
// ANTHROPIC_*/MCP_*/CLAUDE_* allowlist is rejected too (not just the explicit
// banned set).
func TestExecute_RefusesNonAllowlistedEnvKey(t *testing.T) {
	b := &Backend{BinaryPath: "/nonexistent/claude", stderrTail: NewStderrTail(1024)}
	err := b.Execute(context.Background(), t.TempDir(), backend.Task{
		TriggerText: "hi",
		CustomEnv:   map[string]string{"FOO": "bar"},
	}, func(backend.Event) {})
	require.Error(t, err)
	require.Contains(t, err.Error(), "custom_env")
	require.Contains(t, err.Error(), "allow-list")
}

// TestExecute_RefusesDangerousArg proves a snapshot carrying
// --dangerously-skip-permissions in CustomArgs makes the daemon refuse the run
// rather than append it to the claude argv.
func TestExecute_RefusesDangerousArg(t *testing.T) {
	b := &Backend{BinaryPath: "/nonexistent/claude", stderrTail: NewStderrTail(1024)}
	var sawEvent bool
	err := b.Execute(context.Background(), t.TempDir(), backend.Task{
		TriggerText: "hi",
		CustomArgs:  []string{"--dangerously-skip-permissions"},
	}, func(backend.Event) { sawEvent = true })
	require.Error(t, err)
	require.Contains(t, err.Error(), "custom_args")
	require.Contains(t, err.Error(), "--dangerously-skip-permissions")
	require.False(t, sawEvent, "no claude subprocess should be spawned when validation fails")
}

// TestValidateSnapshotEnv covers the helper directly, mirroring the
// service-side agent_validate_test.go cases.
func TestValidateSnapshotEnv(t *testing.T) {
	require.Error(t, validateSnapshotEnv(map[string]string{"PATH": "/evil"}))
	require.Error(t, validateSnapshotEnv(map[string]string{"LD_PRELOAD": "x"}))
	require.Error(t, validateSnapshotEnv(map[string]string{"FOO": "bar"}))
	require.NoError(t, validateSnapshotEnv(map[string]string{"ANTHROPIC_BASE_URL": "https://x"}))
	require.NoError(t, validateSnapshotEnv(map[string]string{"MCP_FOO": "x"}))
	require.NoError(t, validateSnapshotEnv(map[string]string{"CLAUDE_BAR": "y"}))
	require.NoError(t, validateSnapshotEnv(nil))
}

// TestValidateSnapshotArgs covers the helper directly.
func TestValidateSnapshotArgs(t *testing.T) {
	require.Error(t, validateSnapshotArgs([]string{"--dangerously-skip-permissions"}))
	require.NoError(t, validateSnapshotArgs([]string{"--temperature", "0.5"}))
	require.NoError(t, validateSnapshotArgs(nil))
}
