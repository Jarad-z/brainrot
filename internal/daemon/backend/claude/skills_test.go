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

// readPluginManifest reads <home>/.brainrot-plugin/.claude-plugin/plugin.json
// and returns the parsed JSON object.
func readPluginManifest(t *testing.T, home string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".brainrot-plugin", ".claude-plugin", "plugin.json"))
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	return m
}

func TestWriteAgentPlugin_HappyPath(t *testing.T) {
	home := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "ship", Content: "# ship\nbody1"},
			{Name: "review", Description: "code review", Content: "# review\nbody2"},
		},
	}
	dir, err := writeAgentPlugin(home, task)
	require.NoError(t, err)
	require.Equal(t, filepath.Join(home, ".brainrot-plugin"), dir)

	manifest := readPluginManifest(t, home)
	require.Equal(t, "reviewer", manifest["name"],
		"plugin.name must default to AgentHandle when PluginName is empty")

	b1, err := os.ReadFile(filepath.Join(home, ".brainrot-plugin", "skills", "ship", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# ship\nbody1", string(b1))

	b2, err := os.ReadFile(filepath.Join(home, ".brainrot-plugin", "skills", "review", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# review\nbody2", string(b2))
}

func TestWriteAgentPlugin_PluginNameOverridesHandle(t *testing.T) {
	home := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		PluginName:  "shipper",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "x"}},
	}
	_, err := writeAgentPlugin(home, task)
	require.NoError(t, err)

	manifest := readPluginManifest(t, home)
	require.Equal(t, "shipper", manifest["name"],
		"PluginName must override AgentHandle when non-empty")
}

func TestWriteAgentPlugin_NoSkillsReturnsEmpty(t *testing.T) {
	home := t.TempDir()
	dir, err := writeAgentPlugin(home, backend.Task{AgentHandle: "reviewer"})
	require.NoError(t, err)
	require.Empty(t, dir,
		"with no skills, no plugin dir should be created and no --plugin-dir should be passed")

	_, err = os.Stat(filepath.Join(home, ".brainrot-plugin"))
	require.True(t, os.IsNotExist(err),
		".brainrot-plugin must not exist when there are no skills")
}

func TestWriteAgentPlugin_RemovesStaleOnEmpty(t *testing.T) {
	home := t.TempDir()
	// Run 1: write a plugin tree.
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "a"}},
	})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(home, ".brainrot-plugin", "skills", "ship", "SKILL.md"))

	// Run 2: same home, no skills. Tree must vanish.
	dir, err := writeAgentPlugin(home, backend.Task{AgentHandle: "reviewer"})
	require.NoError(t, err)
	require.Empty(t, dir)

	_, err = os.Stat(filepath.Join(home, ".brainrot-plugin"))
	require.True(t, os.IsNotExist(err),
		".brainrot-plugin must be removed on a no-skills run")
}

func TestWriteAgentPlugin_RemovesStaleSkillOnUpdate(t *testing.T) {
	home := t.TempDir()
	// Run 1: stale + keeper.
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "stale", Content: "old"},
			{Name: "keep", Content: "v1"},
		},
	})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(home, ".brainrot-plugin", "skills", "stale", "SKILL.md"))

	// Run 2: only keeper.
	_, err = writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "keep", Content: "v2"}},
	})
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(home, ".brainrot-plugin", "skills", "stale"))
	require.True(t, os.IsNotExist(err), "stale skill must be removed")
	b, err := os.ReadFile(filepath.Join(home, ".brainrot-plugin", "skills", "keep", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "v2", string(b))
}

func TestWriteAgentPlugin_RemovesLegacySkillsDir(t *testing.T) {
	home := t.TempDir()
	// Pre-populate the legacy location AND the credentials file that must
	// survive removal.
	legacyRoot := filepath.Join(home, ".claude", "skills")
	require.NoError(t, os.MkdirAll(filepath.Join(legacyRoot, "old"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(legacyRoot, "old", "SKILL.md"), []byte("stale"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte("{}"), 0o600))

	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "x"}},
	})
	require.NoError(t, err)

	_, err = os.Stat(legacyRoot)
	require.True(t, os.IsNotExist(err),
		"legacy <home>/.claude/skills/ must be removed")

	require.FileExists(t, filepath.Join(home, ".claude", ".credentials.json"),
		"credentials file in <home>/.claude/ must NOT be removed")
}

func TestWriteAgentPlugin_RejectsPathTraversalInSkillName(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "../etc", Content: "evil"}},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "invalid")

	_, err = os.Stat(filepath.Join(home, "..", "etc"))
	require.True(t, os.IsNotExist(err), "path traversal escaped: %v", err)
}

func TestWriteAgentPlugin_RejectsPathTraversalInPluginName(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		PluginName:  "../escape",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "x"}},
	})
	require.Error(t, err,
		"PluginName must be re-validated daemon-side as defense in depth — service-level validation is not trusted")

	_, err = os.Stat(filepath.Join(home, "..", "escape"))
	require.True(t, os.IsNotExist(err), "plugin name escaped: %v", err)
}

func TestWriteAgentPlugin_RejectsSkillNameConflict(t *testing.T) {
	home := t.TempDir()
	_, err := writeAgentPlugin(home, backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "ship", Content: "a"},
			{Name: "ship", Content: "b"},
		},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "conflict")
}
