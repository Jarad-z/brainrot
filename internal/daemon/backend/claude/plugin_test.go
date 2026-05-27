package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// TestStage_WritesCommands verifies commands/<name>.md is written byte-for-byte.
func TestStage_WritesCommands(t *testing.T) {
	wd := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		Commands: []backend.CommandSpec{
			{Name: "review", Content: "# /review\nGo review the diff."},
			{Name: "ship", Description: "ship the branch", Content: "# /ship\nShip it."},
		},
	}
	cd := stageWithFakeHome(t, wd, task)

	b1, err := os.ReadFile(filepath.Join(cd, "commands", "review.md"))
	require.NoError(t, err)
	require.Equal(t, "# /review\nGo review the diff.", string(b1))

	b2, err := os.ReadFile(filepath.Join(cd, "commands", "ship.md"))
	require.NoError(t, err)
	require.Equal(t, "# /ship\nShip it.", string(b2))
}

func TestStage_WritesSubagents(t *testing.T) {
	wd := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		Subagents: []backend.SubagentSpec{
			{Name: "fact-checker", Content: "---\nmodel: claude-haiku-4-5\n---\nFact-check claims."},
		},
	}
	cd := stageWithFakeHome(t, wd, task)

	b, err := os.ReadFile(filepath.Join(cd, "agents", "fact-checker.md"))
	require.NoError(t, err)
	require.Equal(t, "---\nmodel: claude-haiku-4-5\n---\nFact-check claims.", string(b))
}

// TestStage_WritesHooks — intrinsic hooks land in settings.json under the
// "hooks" key (project-scope hook discovery), NOT in hooks/hooks.json
// (which is plugin-scope and ignored at the project layer).
func TestStage_WritesHooks(t *testing.T) {
	wd := t.TempDir()
	hooks := []byte(`{"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"echo edited"}]}]}`)
	task := backend.Task{
		AgentHandle: "reviewer",
		Hooks:       json.RawMessage(hooks),
	}
	cd := stageWithFakeHome(t, wd, task)

	settingsBytes, err := os.ReadFile(filepath.Join(cd, "settings.json"))
	require.NoError(t, err)

	var settings map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(settingsBytes, &settings))
	raw, ok := settings["hooks"]
	require.True(t, ok, "settings.json must have a hooks key")

	// Compare semantically — JSON re-encode normalizes whitespace, so
	// don't byte-compare against the raw blob.
	var got, want map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	require.NoError(t, json.Unmarshal(hooks, &want))
	require.Equal(t, want, got, "hooks payload must round-trip through settings.json")

	// Settings file must be 0o600 (the hook commands may carry secrets).
	info, err := os.Stat(filepath.Join(cd, "settings.json"))
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&0o600, "settings.json must be readable+writable by owner")

	// Old plugin-scope hooks/hooks.json must NOT exist.
	_, err = os.Stat(filepath.Join(cd, "hooks", "hooks.json"))
	require.True(t, os.IsNotExist(err), "hooks/hooks.json is the dead plugin-scope path")
}

// TestStage_WritesMCPConfig — MCP servers live at <workdir>/.mcp.json
// (project root, not .claude/). Per claude docs, this is the auto-discovered
// project-scope path for MCP server configs.
func TestStage_WritesMCPConfig(t *testing.T) {
	wd := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		MCPConfig: map[string]any{
			"mcpServers": map[string]any{
				"filesystem": map[string]any{
					"command": "npx",
					"args":    []any{"-y", "@modelcontextprotocol/server-filesystem", "/tmp"},
				},
			},
		},
	}
	stageWithFakeHome(t, wd, task)

	mcpBytes, err := os.ReadFile(filepath.Join(wd, ".mcp.json"))
	require.NoError(t, err)
	var mcp map[string]any
	require.NoError(t, json.Unmarshal(mcpBytes, &mcp))
	servers, ok := mcp["mcpServers"].(map[string]any)
	require.True(t, ok, ".mcp.json must use the wrapped {mcpServers:{...}} shape")
	require.Contains(t, servers, "filesystem")
}

// User passes mcp_config WITHOUT the "mcpServers" wrapper. The daemon
// auto-wraps so the .mcp.json file always uses the wrapped shape claude
// expects.
func TestStage_MCPWithoutMcpServersKeyGetsWrapped(t *testing.T) {
	wd := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		MCPConfig: map[string]any{
			"filesystem": map[string]any{"command": "npx", "args": []any{}},
		},
	}
	stageWithFakeHome(t, wd, task)

	mcpBytes, err := os.ReadFile(filepath.Join(wd, ".mcp.json"))
	require.NoError(t, err)
	var mcp map[string]any
	require.NoError(t, json.Unmarshal(mcpBytes, &mcp))
	servers, ok := mcp["mcpServers"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, servers, "filesystem",
		"a bare {serverName: ...} map must be auto-wrapped under mcpServers")
}

// Hooks defaulting to "{}" (the DB default) must NOT cause us to write a
// settings.json with an empty hooks key.
func TestStage_EmptyHooksObjectTreatedAsAbsent(t *testing.T) {
	wd := t.TempDir()
	cd := stageWithFakeHome(t, wd, backend.Task{
		AgentHandle: "reviewer",
		Hooks:       json.RawMessage("{}"),
	})
	_, err := os.Stat(filepath.Join(cd, "settings.json"))
	require.True(t, os.IsNotExist(err), "hooks=={} should not create settings.json")
}

func TestStage_RejectsPathTraversalInCommandName(t *testing.T) {
	wd := t.TempDir()
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	err := stageWorkdirClaudeDir(wd, backend.Task{
		AgentHandle: "reviewer",
		Commands:    []backend.CommandSpec{{Name: "../etc", Content: "evil"}},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "invalid")
}

func TestStage_RejectsPathTraversalInSubagentName(t *testing.T) {
	wd := t.TempDir()
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	err := stageWorkdirClaudeDir(wd, backend.Task{
		AgentHandle: "reviewer",
		Subagents:   []backend.SubagentSpec{{Name: "../escape", Content: "evil"}},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "invalid")
}

func TestStage_RejectsCommandNameConflict(t *testing.T) {
	wd := t.TempDir()
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	err := stageWorkdirClaudeDir(wd, backend.Task{
		AgentHandle: "reviewer",
		Commands: []backend.CommandSpec{
			{Name: "ship", Content: "a"},
			{Name: "ship", Content: "b"},
		},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "conflict")
}

// Wiping <workdir>/.claude/ on re-stage must also clear .mcp.json (separate
// path, separate wipe step) so a removed MCP config doesn't leak forward.
func TestStage_WipesStaleMCPConfigBetweenRuns(t *testing.T) {
	wd := t.TempDir()
	stageWithFakeHome(t, wd, backend.Task{
		AgentHandle: "reviewer",
		MCPConfig:   map[string]any{"foo": map[string]any{"command": "x"}},
	})
	require.FileExists(t, filepath.Join(wd, ".mcp.json"))

	stageWithFakeHome(t, wd, backend.Task{AgentHandle: "reviewer"})
	_, err := os.Stat(filepath.Join(wd, ".mcp.json"))
	require.True(t, os.IsNotExist(err), "stale .mcp.json must be wiped")
}
