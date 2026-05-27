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

// stageWithFakeHome wraps stageWorkdirClaudeDir, redirecting ~/.claude.json
// writes to a per-test temp dir so the trust-dialog acceptance step doesn't
// touch the real operator HOME. Returns the workdir's .claude path for
// assertions.
func stageWithFakeHome(t *testing.T, workdir string, task backend.Task) string {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)
	require.NoError(t, stageWorkdirClaudeDir(workdir, task))
	return filepath.Join(workdir, ".claude")
}

func TestStage_HappyPath(t *testing.T) {
	wd := t.TempDir()
	task := backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "ship", Content: "# ship\nbody1"},
			{Name: "review", Description: "code review", Content: "# review\nbody2"},
		},
	}
	cd := stageWithFakeHome(t, wd, task)

	b1, err := os.ReadFile(filepath.Join(cd, "skills", "ship", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# ship\nbody1", string(b1))

	b2, err := os.ReadFile(filepath.Join(cd, "skills", "review", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# review\nbody2", string(b2))
}

func TestStage_NoIntrinsicsAndNoPluginsStillCreatesClaudeDir(t *testing.T) {
	wd := t.TempDir()
	cd := stageWithFakeHome(t, wd, backend.Task{AgentHandle: "reviewer"})
	// Empty intrinsics + no plugins still creates an empty .claude/ — the
	// CLI needs the dir to exist for any future runtime writes, and the
	// trust-acceptance step assumes the workdir is initialized.
	info, err := os.Stat(cd)
	require.NoError(t, err)
	require.True(t, info.IsDir())
}

func TestStage_WipesStaleSkillsBetweenRuns(t *testing.T) {
	wd := t.TempDir()
	cd1 := stageWithFakeHome(t, wd, backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "stale", Content: "old"},
			{Name: "keep", Content: "v1"},
		},
	})
	require.FileExists(t, filepath.Join(cd1, "skills", "stale", "SKILL.md"))

	cd2 := stageWithFakeHome(t, wd, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "keep", Content: "v2"}},
	})
	_, err := os.Stat(filepath.Join(cd2, "skills", "stale"))
	require.True(t, os.IsNotExist(err), "stale skill must vanish on re-stage")
	b, err := os.ReadFile(filepath.Join(cd2, "skills", "keep", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "v2", string(b))
}

func TestStage_RemovesEntireClaudeDirOnReset(t *testing.T) {
	wd := t.TempDir()
	cd1 := stageWithFakeHome(t, wd, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "ship", Content: "a"}},
		Commands:    []backend.CommandSpec{{Name: "review", Content: "x"}},
		Hooks:       json.RawMessage(`{"PostToolUse":[{"matcher":"Edit","hooks":[]}]}`),
	})
	require.FileExists(t, filepath.Join(cd1, "skills", "ship", "SKILL.md"))
	require.FileExists(t, filepath.Join(cd1, "commands", "review.md"))
	require.FileExists(t, filepath.Join(cd1, "settings.json"))

	cd2 := stageWithFakeHome(t, wd, backend.Task{AgentHandle: "reviewer"})
	// All three stale subtrees / files vanish.
	for _, p := range []string{
		filepath.Join(cd2, "skills"),
		filepath.Join(cd2, "commands"),
		filepath.Join(cd2, "agents"),
		filepath.Join(cd2, "settings.json"),
	} {
		_, err := os.Stat(p)
		require.True(t, os.IsNotExist(err), "stale path %s must not exist", p)
	}
}

func TestStage_RejectsPathTraversalInSkillName(t *testing.T) {
	wd := t.TempDir()
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	err := stageWorkdirClaudeDir(wd, backend.Task{
		AgentHandle: "reviewer",
		Skills:      []backend.SkillSpec{{Name: "../etc", Content: "evil"}},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "invalid")

	// Path-traversal must NOT have escaped the workdir parent.
	_, statErr := os.Stat(filepath.Join(wd, "..", "etc"))
	require.True(t, os.IsNotExist(statErr), "path traversal escaped: %v", statErr)
}

func TestStage_RejectsSkillNameConflict(t *testing.T) {
	wd := t.TempDir()
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	err := stageWorkdirClaudeDir(wd, backend.Task{
		AgentHandle: "reviewer",
		Skills: []backend.SkillSpec{
			{Name: "ship", Content: "a"},
			{Name: "ship", Content: "b"},
		},
	})
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "conflict")
}
