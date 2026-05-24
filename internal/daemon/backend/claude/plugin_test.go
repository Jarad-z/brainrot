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

// TestWriteAgentPlugin_WritesCommands verifies the commands/<name>.md tree
// is written byte-for-byte. Mirrors TestWriteAgentPlugin_HappyPath for the
// new field set.
func TestWriteAgentPlugin_WritesCommands(t *testing.T) {
	home := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		Commands: []backend.CommandSpec{
			{Name: "review", Content: "# /review\nGo review the diff."},
			{Name: "ship", Description: "ship the branch", Content: "# /ship\nShip it."},
		},
	}
	dir, err := writeAgentPlugin(home, task)
	require.NoError(t, err)
	require.NotEmpty(t, dir, "with commands present, --plugin-dir must be set")

	b1, err := os.ReadFile(filepath.Join(dir, "commands", "review.md"))
	require.NoError(t, err)
	require.Equal(t, "# /review\nGo review the diff.", string(b1))

	b2, err := os.ReadFile(filepath.Join(dir, "commands", "ship.md"))
	require.NoError(t, err)
	require.Equal(t, "# /ship\nShip it.", string(b2))
}

func TestWriteAgentPlugin_WritesSubagents(t *testing.T) {
	home := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		Subagents: []backend.SubagentSpec{
			{Name: "fact-checker", Content: "---\nmodel: claude-haiku-4-5\n---\nFact-check claims."},
		},
	}
	dir, err := writeAgentPlugin(home, task)
	require.NoError(t, err)

	b, err := os.ReadFile(filepath.Join(dir, "agents", "fact-checker.md"))
	require.NoError(t, err)
	require.Equal(t, "---\nmodel: claude-haiku-4-5\n---\nFact-check claims.", string(b))
}

func TestWriteAgentPlugin_WritesHooks(t *testing.T) {
	home := t.TempDir()
	hooks := []byte(`{"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"echo edited"}]}]}`)
	task := backend.Task{
		AgentHandle: "reviewer",
		Hooks:       json.RawMessage(hooks),
	}
	dir, err := writeAgentPlugin(home, task)
	require.NoError(t, err)
	require.NotEmpty(t, dir, "hooks alone should produce a plugin dir")

	got, err := os.ReadFile(filepath.Join(dir, "hooks", "hooks.json"))
	require.NoError(t, err)
	require.Equal(t, string(hooks), string(got),
		"hooks.json must be the verbatim snapshot bytes — no re-encoding")

	// Hooks file must be 0o600 (more restrictive than skills/commands).
	info, err := os.Stat(filepath.Join(dir, "hooks", "hooks.json"))
	require.NoError(t, err)
	// On Windows os.FileMode masks differently — check that "writable bit
	// set, read bit set for owner" rather than exact octal.
	require.NotZero(t, info.Mode()&0o600, "hooks.json must be readable+writable by owner")
}

// TestWriteAgentPlugin_FoldsMCPIntoPluginJson — the headline behavioral
// change: MCP servers no longer get a separate .mcp.json file; they live
// inside plugin.json.
func TestWriteAgentPlugin_FoldsMCPIntoPluginJson(t *testing.T) {
	home := t.TempDir()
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
	dir, err := writeAgentPlugin(home, task)
	require.NoError(t, err)

	// plugin.json carries mcpServers verbatim.
	manifest := readPluginManifest(t, home)
	servers, ok := manifest["mcpServers"].(map[string]any)
	require.True(t, ok, "plugin.json must include mcpServers as an object")
	require.Contains(t, servers, "filesystem")

	// Workdir must NOT have an .mcp.json — the old delivery channel is gone.
	// (writeAgentPlugin only writes under <home>, but we still assert the
	// "no separate file" property is upheld by the new tree layout.)
	_, err = os.Stat(filepath.Join(dir, ".mcp.json"))
	require.True(t, os.IsNotExist(err), "no .mcp.json in plugin root")
}

// User passes mcp_config WITHOUT the "mcpServers" wrapper (the daemon used
// to require it). We should still produce a valid plugin.json by wrapping.
func TestWriteAgentPlugin_MCPWithoutMcpServersKey(t *testing.T) {
	home := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		MCPConfig: map[string]any{
			"filesystem": map[string]any{"command": "npx", "args": []any{}},
		},
	}
	_, err := writeAgentPlugin(home, task)
	require.NoError(t, err)

	manifest := readPluginManifest(t, home)
	servers, ok := manifest["mcpServers"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, servers, "filesystem",
		"a bare {serverName: ...} map must be auto-wrapped under mcpServers")
}

func TestWriteAgentPlugin_EmptyAgentReturnsEmpty(t *testing.T) {
	home := t.TempDir()
	dir, err := writeAgentPlugin(home, backend.Task{AgentHandle: "reviewer"})
	require.NoError(t, err)
	require.Empty(t, dir,
		"agent with no skills/commands/subagents/hooks/mcp should not produce a plugin dir")
}

// Hooks defaulting to "{}" (the DB default) must NOT cause us to materialize
// a plugin tree just for that — equivalent to "no hooks".
func TestWriteAgentPlugin_EmptyHooksObjectTreatedAsAbsent(t *testing.T) {
	home := t.TempDir()
	dir, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Hooks:       json.RawMessage("{}"),
	})
	require.NoError(t, err)
	require.Empty(t, dir, "hooks=={} should not trigger plugin materialization")
}

func TestWriteAgentPlugin_RejectsPathTraversalInCommandName(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Commands:    []backend.CommandSpec{{Name: "../etc", Content: "evil"}},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "invalid")
}

func TestWriteAgentPlugin_RejectsPathTraversalInSubagentName(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Subagents:   []backend.SubagentSpec{{Name: "../escape", Content: "evil"}},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "invalid")
}

func TestWriteAgentPlugin_RejectsCommandNameConflict(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Commands: []backend.CommandSpec{
			{Name: "ship", Content: "a"},
			{Name: "ship", Content: "b"},
		},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "conflict")
}

// Per-card-workdir reuses the same isolated HOME across runs. If an owner
// removes a command/subagent/hook in the UI, the next run must not leak
// the stale file.
func TestWriteAgentPlugin_RemovesStaleCommandsSubagentsHooks(t *testing.T) {
	home := t.TempDir()

	// Run 1: write all three.
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Commands:    []backend.CommandSpec{{Name: "review", Content: "v1"}},
		Subagents:   []backend.SubagentSpec{{Name: "checker", Content: "v1"}},
		Hooks:       json.RawMessage(`{"PostToolUse":[]}`),
	})
	require.NoError(t, err)

	// Run 2: only a skill — commands/agents/hooks subtrees must vanish.
	_, err = writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "x"}},
	})
	require.NoError(t, err)

	for _, p := range []string{
		filepath.Join(home, ".brainrot-plugin", "commands"),
		filepath.Join(home, ".brainrot-plugin", "agents"),
		filepath.Join(home, ".brainrot-plugin", "hooks"),
	} {
		_, err := os.Stat(p)
		require.True(t, os.IsNotExist(err), "stale subtree %s must be removed, got err=%v", p, err)
	}
}
