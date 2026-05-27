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

// makeBaseIntrinsics seeds <claudeDir> with one intrinsic skill, command,
// and sub-agent — what stageWorkdirClaudeDir would have produced before
// overlayPluginsIntoClaudeDir runs. Returns the intrinsic-name sets the
// overlay function needs to detect collisions.
func makeBaseIntrinsics(t *testing.T, claudeDir string) (map[string]bool, map[string]bool, map[string]bool) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(claudeDir, "skills", "intrinsic-skill"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(claudeDir, "skills", "intrinsic-skill", "SKILL.md"), []byte("intrinsic"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(claudeDir, "commands"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(claudeDir, "commands", "intrinsic-cmd.md"), []byte("intrinsic"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(claudeDir, "agents"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(claudeDir, "agents", "intrinsic-sub.md"), []byte("intrinsic"), 0o644))

	return map[string]bool{"intrinsic-skill": true},
		map[string]bool{"intrinsic-cmd": true},
		map[string]bool{"intrinsic-sub": true}
}

func TestOverlay_NewItemsLandWithoutPrefix(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	skills, cmds, subs := makeBaseIntrinsics(t, claudeDir)

	zipPath, sum := makeTestPluginZip(t, dir, map[string]string{
		"plugin.json":              `{"name":"coord","version":"0.1.0"}`,
		"skills/dispatch/SKILL.md": "dispatch skill",
		"commands/say-hi.md":       "say-hi cmd",
		"agents/reviewer.md":       "reviewer subagent",
	})

	err := overlayPluginsIntoClaudeDir(claudeDir, []backend.PluginAttachment{
		{
			PluginName:     "coord",
			Version:        "0.1.0",
			CachedZipPath:  zipPath,
			ChecksumSHA256: sum,
		},
	}, skills, cmds, subs)
	require.NoError(t, err)

	// Plugin items land as LOOSE files with no prefix.
	require.FileExists(t, filepath.Join(claudeDir, "skills", "dispatch", "SKILL.md"))
	require.FileExists(t, filepath.Join(claudeDir, "commands", "say-hi.md"))
	require.FileExists(t, filepath.Join(claudeDir, "agents", "reviewer.md"))

	// Intrinsics untouched.
	require.FileExists(t, filepath.Join(claudeDir, "skills", "intrinsic-skill", "SKILL.md"))
	require.FileExists(t, filepath.Join(claudeDir, "commands", "intrinsic-cmd.md"))
	require.FileExists(t, filepath.Join(claudeDir, "agents", "intrinsic-sub.md"))

	// The old `<plugin>__<name>` prefixed path must NOT be created.
	_, err = os.Stat(filepath.Join(claudeDir, "skills", "coord__dispatch"))
	require.True(t, os.IsNotExist(err), "old __ prefix layout must be gone")
}

func TestOverlay_AgentIntrinsicWinsOnConflict(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	skills, cmds, subs := makeBaseIntrinsics(t, claudeDir)

	zipPath, sum := makeTestPluginZip(t, dir, map[string]string{
		"plugin.json":                     `{"name":"coord","version":"0.1.0"}`,
		"skills/intrinsic-skill/SKILL.md": "PLUGIN OVERRIDES INTRINSIC",
		"commands/intrinsic-cmd.md":       "PLUGIN OVERRIDES INTRINSIC",
		"agents/intrinsic-sub.md":         "PLUGIN OVERRIDES INTRINSIC",
	})

	err := overlayPluginsIntoClaudeDir(claudeDir, []backend.PluginAttachment{
		{
			PluginName:     "coord",
			Version:        "0.1.0",
			CachedZipPath:  zipPath,
			ChecksumSHA256: sum,
		},
	}, skills, cmds, subs)
	require.NoError(t, err)

	// Intrinsic contents unchanged in all three categories.
	skillBytes, err := os.ReadFile(filepath.Join(claudeDir, "skills", "intrinsic-skill", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "intrinsic", string(skillBytes))

	cmdBytes, err := os.ReadFile(filepath.Join(claudeDir, "commands", "intrinsic-cmd.md"))
	require.NoError(t, err)
	require.Equal(t, "intrinsic", string(cmdBytes))

	subBytes, err := os.ReadFile(filepath.Join(claudeDir, "agents", "intrinsic-sub.md"))
	require.NoError(t, err)
	require.Equal(t, "intrinsic", string(subBytes))
}

func TestOverlay_FirstAttachedWinsBetweenPlugins(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	skills, cmds, subs := makeBaseIntrinsics(t, claudeDir)

	dirA := filepath.Join(dir, "a")
	dirB := filepath.Join(dir, "b")
	require.NoError(t, os.MkdirAll(dirA, 0o755))
	require.NoError(t, os.MkdirAll(dirB, 0o755))

	zipA, sumA := makeTestPluginZip(t, dirA, map[string]string{
		"plugin.json":              `{"name":"alpha","version":"0.1.0"}`,
		"skills/dispatch/SKILL.md": "FROM ALPHA",
	})
	zipB, sumB := makeTestPluginZip(t, dirB, map[string]string{
		"plugin.json":              `{"name":"beta","version":"0.1.0"}`,
		"skills/dispatch/SKILL.md": "FROM BETA",
	})
	// Two different plugins, same skill name "dispatch". First-attached
	// wins; the second's content must NOT clobber.

	err := overlayPluginsIntoClaudeDir(claudeDir, []backend.PluginAttachment{
		{PluginName: "alpha", Version: "0.1.0", CachedZipPath: zipA, ChecksumSHA256: sumA},
		{PluginName: "beta", Version: "0.1.0", CachedZipPath: zipB, ChecksumSHA256: sumB},
	}, skills, cmds, subs)
	require.NoError(t, err)

	got, err := os.ReadFile(filepath.Join(claudeDir, "skills", "dispatch", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "FROM ALPHA", string(got), "first attached plugin wins; second skipped")
}

// Plugin hooks merge into <claudeDir>/settings.json's hooks key, NOT into
// the dead <claudeDir>/hooks/hooks.json plugin-scope path.
func TestOverlay_HooksMergeIntoSettings(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	require.NoError(t, os.MkdirAll(claudeDir, 0o755))

	// Seed settings.json with an existing intrinsic hook so we can verify
	// concat behavior.
	require.NoError(t, writeSettingsHooks(claudeDir,
		json.RawMessage(`{"UserPromptSubmit":[{"matcher":"intrinsic"}]}`)))

	zipPath, sum := makeTestPluginZip(t, dir, map[string]string{
		"plugin.json":      `{"name":"coord","version":"0.1.0"}`,
		"hooks/hooks.json": `{"UserPromptSubmit":[{"matcher":"plugin"}],"PreToolUse":[{"matcher":"x"}]}`,
	})

	err := overlayPluginsIntoClaudeDir(claudeDir,
		[]backend.PluginAttachment{
			{PluginName: "coord", Version: "0.1.0", CachedZipPath: zipPath, ChecksumSHA256: sum},
		},
		map[string]bool{}, map[string]bool{}, map[string]bool{},
	)
	require.NoError(t, err)

	// Final state lives in settings.json under "hooks".
	settingsBytes, err := os.ReadFile(filepath.Join(claudeDir, "settings.json"))
	require.NoError(t, err)
	var settings map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(settingsBytes, &settings))
	hooksRaw, ok := settings["hooks"]
	require.True(t, ok)
	var hooks map[string][]map[string]string
	require.NoError(t, json.Unmarshal(hooksRaw, &hooks))
	require.Equal(t,
		[]map[string]string{{"matcher": "intrinsic"}, {"matcher": "plugin"}},
		hooks["UserPromptSubmit"])
	require.Equal(t,
		[]map[string]string{{"matcher": "x"}},
		hooks["PreToolUse"])

	// Dead plugin-scope path must NOT exist.
	_, err = os.Stat(filepath.Join(claudeDir, "hooks", "hooks.json"))
	require.True(t, os.IsNotExist(err), "hooks/hooks.json is the dead plugin-scope path")
}

func TestOverlay_SkippedWhenCacheMissing(t *testing.T) {
	dir := t.TempDir()
	claudeDir := filepath.Join(dir, ".claude")
	skills, cmds, subs := makeBaseIntrinsics(t, claudeDir)

	err := overlayPluginsIntoClaudeDir(claudeDir, []backend.PluginAttachment{
		{PluginName: "broken", CachedZipPath: ""}, // empty cache → skipped
	}, skills, cmds, subs)
	require.NoError(t, err)

	// Intrinsics untouched.
	require.FileExists(t, filepath.Join(claudeDir, "skills", "intrinsic-skill", "SKILL.md"))
}

func TestAcceptWorkspaceTrust_WritesAndIsIdempotent(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	wd := t.TempDir()
	require.NoError(t, acceptWorkspaceTrust(wd))

	// File created; entry has hasTrustDialogAccepted: true keyed by absolute
	// forward-slashed path.
	key := filepath.ToSlash(wd)
	raw, err := os.ReadFile(filepath.Join(tmpHome, ".claude.json"))
	require.NoError(t, err)
	var root map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &root))
	projectsRaw, ok := root["projects"]
	require.True(t, ok)
	var projects map[string]map[string]any
	require.NoError(t, json.Unmarshal(projectsRaw, &projects))
	entry, ok := projects[key]
	require.True(t, ok, "project entry must exist for %s", key)
	require.Equal(t, true, entry["hasTrustDialogAccepted"])

	// Second call is a no-op and must NOT corrupt unrelated fields. Add an
	// unrelated key first; ensure it's preserved.
	entry["myOtherField"] = "preserved"
	projects[key] = entry
	projectsRaw2, _ := json.Marshal(projects)
	root["projects"] = projectsRaw2
	out, _ := json.MarshalIndent(root, "", "  ")
	require.NoError(t, os.WriteFile(filepath.Join(tmpHome, ".claude.json"), out, 0o600))

	require.NoError(t, acceptWorkspaceTrust(wd))

	raw2, _ := os.ReadFile(filepath.Join(tmpHome, ".claude.json"))
	var root2 map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw2, &root2))
	var projects2 map[string]map[string]any
	require.NoError(t, json.Unmarshal(root2["projects"], &projects2))
	require.Equal(t, "preserved", projects2[key]["myOtherField"],
		"second call must not nuke unrelated fields on the project entry")
}

func TestAcceptWorkspaceTrust_PreservesOtherProjectEntries(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	// Pre-seed ~/.claude.json with an existing project entry.
	preExisting := map[string]any{
		"projects": map[string]any{
			"D:/some/other/project": map[string]any{
				"hasTrustDialogAccepted": true,
				"importantField":         "must-survive",
			},
		},
		"hasCompletedOnboarding": true,
	}
	pre, _ := json.MarshalIndent(preExisting, "", "  ")
	require.NoError(t, os.WriteFile(filepath.Join(tmpHome, ".claude.json"), pre, 0o600))

	wd := t.TempDir()
	require.NoError(t, acceptWorkspaceTrust(wd))

	raw, _ := os.ReadFile(filepath.Join(tmpHome, ".claude.json"))
	var root map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &root))
	var projects map[string]map[string]any
	require.NoError(t, json.Unmarshal(root["projects"], &projects))

	// Original project entry intact.
	require.Equal(t, "must-survive", projects["D:/some/other/project"]["importantField"])
	// New entry added for the workdir.
	key := filepath.ToSlash(wd)
	require.Equal(t, true, projects[key]["hasTrustDialogAccepted"])
	// Top-level non-projects key preserved.
	var onboard bool
	require.NoError(t, json.Unmarshal(root["hasCompletedOnboarding"], &onboard))
	require.Equal(t, true, onboard)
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
