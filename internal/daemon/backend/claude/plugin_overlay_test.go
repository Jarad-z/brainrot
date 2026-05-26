package claude

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// makeTestPluginZip builds an in-memory plugin zip with the entries given.
// Returns the on-disk path and its sha256 hex digest (computed via the same
// helper the overlay uses, so tests can pass it through verbatim).
func makeTestPluginZip(t *testing.T, dir string, entries map[string]string) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())

	path := filepath.Join(dir, "plugin.zip")
	require.NoError(t, os.WriteFile(path, buf.Bytes(), 0o644))
	sum, err := sha256FileHex(path)
	require.NoError(t, err)
	return path, sum
}

// makeBaseAgentTree builds a minimal .brainrot-plugin tree under root with
// one intrinsic skill, command, and sub-agent. Mirrors what writeAgentPlugin
// produces before the overlay step.
func makeBaseAgentTree(t *testing.T, root string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "skills", "intrinsic-skill"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "skills", "intrinsic-skill", "SKILL.md"), []byte("intrinsic"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "commands"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "commands", "intrinsic-cmd.md"), []byte("intrinsic"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "agents", "intrinsic-sub.md"), []byte("intrinsic"), 0o644))
}

func TestOverlayPlugins_NewItemsLand(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, ".brainrot-plugin")
	makeBaseAgentTree(t, root)

	zipPath, sum := makeTestPluginZip(t, dir, map[string]string{
		"plugin.json":             `{"name":"coord","version":"0.1.0"}`,
		"skills/dispatch/SKILL.md": "dispatch skill",
		"commands/say-hi.md":      "say-hi cmd",
		"agents/reviewer.md":      "reviewer subagent",
	})

	err := overlayPlugins(root, []backend.PluginAttachment{
		{
			PluginName:     "coord",
			Version:        "0.1.0",
			CachedZipPath:  zipPath,
			ChecksumSHA256: sum,
		},
	})
	require.NoError(t, err)

	// Plugin items appear under <plugin>__<name> prefix.
	require.FileExists(t, filepath.Join(root, "skills", "coord__dispatch", "SKILL.md"))
	require.FileExists(t, filepath.Join(root, "commands", "coord__say-hi.md"))
	require.FileExists(t, filepath.Join(root, "agents", "coord__reviewer.md"))

	// Intrinsics untouched.
	require.FileExists(t, filepath.Join(root, "skills", "intrinsic-skill", "SKILL.md"))
	require.FileExists(t, filepath.Join(root, "commands", "intrinsic-cmd.md"))
}

func TestOverlayPlugins_AgentIntrinsicWinsOnConflict(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, ".brainrot-plugin")
	makeBaseAgentTree(t, root)

	zipPath, sum := makeTestPluginZip(t, dir, map[string]string{
		"plugin.json":                         `{"name":"coord","version":"0.1.0"}`,
		"skills/intrinsic-skill/SKILL.md":     "PLUGIN OVERRIDES INTRINSIC",
		"commands/intrinsic-cmd.md":           "PLUGIN OVERRIDES INTRINSIC",
	})

	err := overlayPlugins(root, []backend.PluginAttachment{
		{
			PluginName:     "coord",
			Version:        "0.1.0",
			CachedZipPath:  zipPath,
			ChecksumSHA256: sum,
		},
	})
	require.NoError(t, err)

	// The agent intrinsic content is unchanged.
	skillBytes, err := os.ReadFile(filepath.Join(root, "skills", "intrinsic-skill", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "intrinsic", string(skillBytes))

	cmdBytes, err := os.ReadFile(filepath.Join(root, "commands", "intrinsic-cmd.md"))
	require.NoError(t, err)
	require.Equal(t, "intrinsic", string(cmdBytes))

	// The plugin's would-be "<plugin>__intrinsic-skill" path is NOT created
	// because we skipped on conflict.
	_, err = os.Stat(filepath.Join(root, "skills", "coord__intrinsic-skill"))
	require.True(t, os.IsNotExist(err), "shadowed plugin skill should not be written")
}

func TestOverlayPlugins_FirstAttachedWinsBetweenPlugins(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, ".brainrot-plugin")
	makeBaseAgentTree(t, root)

	dirA := filepath.Join(dir, "a")
	dirB := filepath.Join(dir, "b")
	require.NoError(t, os.MkdirAll(dirA, 0o755))
	require.NoError(t, os.MkdirAll(dirB, 0o755))

	zipA, sumA := makeTestPluginZip(t, dirA, map[string]string{
		"plugin.json":            `{"name":"alpha","version":"0.1.0"}`,
		"skills/dispatch/SKILL.md": "FROM ALPHA",
	})
	zipB, sumB := makeTestPluginZip(t, dirB, map[string]string{
		"plugin.json":            `{"name":"alpha","version":"0.1.0"}`,
		"skills/dispatch/SKILL.md": "FROM BETA",
	})
	// Both attachments use "alpha" as plugin-name → same disk prefix
	// "alpha__dispatch". The first-attached entry wins; the second's
	// content must NOT clobber.

	err := overlayPlugins(root, []backend.PluginAttachment{
		{PluginName: "alpha", Version: "0.1.0", CachedZipPath: zipA, ChecksumSHA256: sumA},
		{PluginName: "alpha", Version: "0.2.0", CachedZipPath: zipB, ChecksumSHA256: sumB},
	})
	require.NoError(t, err)

	got, err := os.ReadFile(filepath.Join(root, "skills", "alpha__dispatch", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "FROM ALPHA", string(got), "first attached plugin wins; second skipped")
}

func TestOverlayPlugins_HooksConcatenated(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, ".brainrot-plugin")
	// Seed an existing intrinsic hooks.json so we can verify concat.
	require.NoError(t, os.MkdirAll(filepath.Join(root, "hooks"), 0o755))
	require.NoError(t, os.WriteFile(
		filepath.Join(root, "hooks", "hooks.json"),
		[]byte(`{"UserPromptSubmit":[{"matcher":"intrinsic"}]}`),
		0o600,
	))

	zipPath, sum := makeTestPluginZip(t, dir, map[string]string{
		"plugin.json":      `{"name":"coord","version":"0.1.0"}`,
		"hooks/hooks.json": `{"UserPromptSubmit":[{"matcher":"plugin"}],"PreToolUse":[{"matcher":"x"}]}`,
	})

	err := overlayPlugins(root, []backend.PluginAttachment{
		{PluginName: "coord", Version: "0.1.0", CachedZipPath: zipPath, ChecksumSHA256: sum},
	})
	require.NoError(t, err)

	merged, err := os.ReadFile(filepath.Join(root, "hooks", "hooks.json"))
	require.NoError(t, err)
	var parsed map[string][]map[string]string
	require.NoError(t, json.Unmarshal(merged, &parsed))
	require.Equal(t, []map[string]string{{"matcher": "intrinsic"}, {"matcher": "plugin"}}, parsed["UserPromptSubmit"])
	require.Equal(t, []map[string]string{{"matcher": "x"}}, parsed["PreToolUse"])
}

func TestOverlayPlugins_SkippedWhenCacheMissing(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, ".brainrot-plugin")
	makeBaseAgentTree(t, root)

	err := overlayPlugins(root, []backend.PluginAttachment{
		{PluginName: "broken", CachedZipPath: ""}, // empty cache → skipped
	})
	require.NoError(t, err)

	// Intrinsics untouched.
	require.FileExists(t, filepath.Join(root, "skills", "intrinsic-skill", "SKILL.md"))
}

func TestWriteTaskContext_HasAllIDsAndPlugins(t *testing.T) {
	workdir := t.TempDir()
	err := writeTaskContext(workdir, backend.Task{
		TaskCardID:  "tc-uuid",
		ProjectID:   "p-uuid",
		WorkspaceID: "ws-uuid",
		AgentID:     "ag-uuid",
		AgentHandle: "writer",
		Plugins: []backend.PluginAttachment{
			{PluginName: "coord", Version: "0.1.0"},
			{PluginName: "handoff", Version: "0.2.0"},
		},
	})
	require.NoError(t, err)
	body, err := os.ReadFile(filepath.Join(workdir, ".agent_context", "task_context.md"))
	require.NoError(t, err)
	s := string(body)
	require.Contains(t, s, "Task ID:** tc-uuid")
	require.Contains(t, s, "Project ID:** p-uuid")
	require.Contains(t, s, "Workspace ID:** ws-uuid")
	require.Contains(t, s, "Agent ID:** ag-uuid")
	require.Contains(t, s, "Agent Handle:** writer")
	require.Contains(t, s, "coord@0.1.0")
	require.Contains(t, s, "handoff@0.2.0")
	require.Contains(t, s, "brainrot --help")
}

func TestWriteTaskContext_NoPluginsShowsNone(t *testing.T) {
	workdir := t.TempDir()
	err := writeTaskContext(workdir, backend.Task{
		TaskCardID: "tc",
		ProjectID:  "p",
	})
	require.NoError(t, err)
	body, err := os.ReadFile(filepath.Join(workdir, ".agent_context", "task_context.md"))
	require.NoError(t, err)
	require.Contains(t, string(body), "Attached plugins:** (none)")
}
