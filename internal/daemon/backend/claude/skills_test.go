package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

func TestWriteAgentSkills_HappyPath(t *testing.T) {
	home := t.TempDir()
	skills := []backend.SkillSpec{
		{Name: "ship", Content: "# ship\nbody1"},
		{Name: "review", Description: "code review", Content: "# review\nbody2"},
	}
	require.NoError(t, writeAgentSkills(home, skills))

	b1, err := os.ReadFile(filepath.Join(home, ".claude", "skills", "ship", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# ship\nbody1", string(b1))

	b2, err := os.ReadFile(filepath.Join(home, ".claude", "skills", "review", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# review\nbody2", string(b2))
}

func TestWriteAgentSkills_EmptyRemovesRoot(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".claude", "skills")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "old"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "old", "SKILL.md"), []byte("stale"), 0o644))

	require.NoError(t, writeAgentSkills(home, nil))

	_, err := os.Stat(root)
	require.True(t, os.IsNotExist(err), "skillsRoot must be removed, got err=%v", err)
}

func TestWriteAgentSkills_RejectsPathTraversal(t *testing.T) {
	home := t.TempDir()
	skills := []backend.SkillSpec{{Name: "../etc", Content: "evil"}}

	err := writeAgentSkills(home, skills)
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "invalid")

	// Verify nothing was written outside skillsRoot — the parent of `home`
	// should be untouched. Easier check: skillsRoot must be either absent or
	// empty (the function removes the root first; with no valid skills it
	// either errors before MkdirAll-ing entries, or leaves an empty dir).
	entries, err := os.ReadDir(filepath.Join(home, ".claude", "skills"))
	if err == nil {
		require.Empty(t, entries, "no skill dirs should exist")
	}
	// And the sibling of `home` (e.g. `home/../etc`) must not exist.
	_, err = os.Stat(filepath.Join(home, "..", "etc"))
	require.True(t, os.IsNotExist(err), "path traversal escaped: %v", err)
}

func TestWriteAgentSkills_RejectsCaseInsensitiveConflict(t *testing.T) {
	home := t.TempDir()
	// The regex already rejects uppercase, so a true case-collision via the
	// regex's allowed alphabet is impossible. We exercise the case-map by
	// passing the SAME name twice — the regex permits one, the seen-map
	// fires on the second.
	skills := []backend.SkillSpec{
		{Name: "ship", Content: "a"},
		{Name: "ship", Content: "b"},
	}
	err := writeAgentSkills(home, skills)
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "conflict")
}

func TestWriteAgentSkills_RemovesStaleOnUpdate(t *testing.T) {
	home := t.TempDir()
	// First write: stale + keeper
	require.NoError(t, writeAgentSkills(home, []backend.SkillSpec{
		{Name: "stale", Content: "old"},
		{Name: "keep", Content: "v1"},
	}))
	require.FileExists(t, filepath.Join(home, ".claude", "skills", "stale", "SKILL.md"))

	// Second write: only keeper
	require.NoError(t, writeAgentSkills(home, []backend.SkillSpec{
		{Name: "keep", Content: "v2"},
	}))

	_, err := os.Stat(filepath.Join(home, ".claude", "skills", "stale"))
	require.True(t, os.IsNotExist(err), "stale skill should be removed")
	b, err := os.ReadFile(filepath.Join(home, ".claude", "skills", "keep", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "v2", string(b))
}
