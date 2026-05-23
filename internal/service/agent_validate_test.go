package service

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateAgentArgs_RejectsDangerousSkipPermissions(t *testing.T) {
	err := validateAgentArgs([]string{"--dangerously-skip-permissions"})
	require.ErrorContains(t, err, "danger")
}

func TestValidateAgentArgs_AllowsSafeArgs(t *testing.T) {
	require.NoError(t, validateAgentArgs([]string{"--temperature", "0.5"}))
}

func TestValidateAgentEnv_BlocksPath(t *testing.T) {
	require.Error(t, validateAgentEnv(map[string]string{"PATH": "/evil"}))
	require.NoError(t, validateAgentEnv(map[string]string{"ANTHROPIC_BASE_URL": "https://x"}))
	require.NoError(t, validateAgentEnv(map[string]string{"MCP_FOO": "x"}))
}

func TestValidateAgentEnv_RejectsUnprefixedKey(t *testing.T) {
	require.Error(t, validateAgentEnv(map[string]string{"FOO": "bar"}))
}

func TestValidateInstructions_RejectsAboveHardLimit(t *testing.T) {
	// 33 KB — one byte over the 32 KB hard limit.
	huge := strings.Repeat("x", 33*1024)
	err := validateInstructions(huge)
	require.Error(t, err)
	require.Contains(t, err.Error(), "32")
}

func TestValidateInstructions_AllowsSoftWarnSize(t *testing.T) {
	// 10 KB — above the 8 KB soft warn but well under the hard limit;
	// must pass without error (soft warn is surfaced via the response
	// field instructions_bytes, never blocks the save).
	mid := strings.Repeat("x", 10*1024)
	require.NoError(t, validateInstructions(mid))
}

func TestValidateInstructions_AllowsEmpty(t *testing.T) {
	require.NoError(t, validateInstructions(""))
}

func TestValidateSkills_RejectsTooMany(t *testing.T) {
	skills := make([]SkillInput, 21)
	for i := range skills {
		skills[i] = SkillInput{Name: "s" + string(rune('a'+i%26)) + string(rune('a'+i/26)), Content: "x"}
	}
	// names overlap by construction → fix to unique ones
	for i := range skills {
		skills[i].Name = "skill" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	require.Error(t, validateSkills(skills))
}

func TestValidateSkills_RejectsHugeContent(t *testing.T) {
	huge := strings.Repeat("y", 64*1024+1)
	err := validateSkills([]SkillInput{{Name: "big", Content: huge}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "65536")
}

func TestValidateSkills_RejectsBadName(t *testing.T) {
	cases := []string{"", "Foo", "1bad", "../etc", "with space", "Über"}
	for _, n := range cases {
		err := validateSkills([]SkillInput{{Name: n, Content: "x"}})
		require.Error(t, err, "name=%q should be rejected", n)
	}
}

func TestValidateSkills_RejectsDuplicate(t *testing.T) {
	err := validateSkills([]SkillInput{
		{Name: "ship", Content: "a"},
		{Name: "ship", Content: "b"},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "重名")
}

func TestValidateSkills_AcceptsValid(t *testing.T) {
	require.NoError(t, validateSkills(nil))
	require.NoError(t, validateSkills([]SkillInput{
		{Name: "ship", Content: "# ship"},
		{Name: "code-review_v2", Content: ""},
	}))
}

// A3 — exact boundary precision for the three documented limits.
// Existing overflow tests use comfortably-over values; these pin the
// off-by-one behavior so a future refactor can't silently shift the cutoff.

func TestValidateInstructions_BoundaryExact(t *testing.T) {
	// 32 KB exactly = pass (limit is `> hardLimit`, not `>=`).
	require.NoError(t, validateInstructions(strings.Repeat("x", 32*1024)))
	// 32 KB + 1 = fail.
	require.Error(t, validateInstructions(strings.Repeat("x", 32*1024+1)))
}

func TestValidateSkills_CountBoundaryExact(t *testing.T) {
	mk := func(n int) []SkillInput {
		out := make([]SkillInput, n)
		for i := range out {
			out[i] = SkillInput{Name: fmt.Sprintf("s%02d", i), Content: "x"}
		}
		return out
	}
	// 20 = pass, 21 = fail.
	require.NoError(t, validateSkills(mk(20)))
	require.Error(t, validateSkills(mk(21)))
}

func TestValidateSkills_ContentBoundaryExact(t *testing.T) {
	// 64 KB exactly = pass, 64 KB + 1 = fail.
	at := strings.Repeat("y", 64*1024)
	over := strings.Repeat("y", 64*1024+1)
	require.NoError(t, validateSkills([]SkillInput{{Name: "ok", Content: at}}))
	require.Error(t, validateSkills([]SkillInput{{Name: "ok", Content: over}}))
}

func TestValidateHandle_Cases(t *testing.T) {
	require.NoError(t, validateHandle("script_v1"))
	require.NoError(t, validateHandle("脚本"))
	require.Error(t, validateHandle(""))
	require.Error(t, validateHandle("with space"))
	require.Error(t, validateHandle("a@b"))
}

func TestValidatePluginName(t *testing.T) {
	// Empty string = "use handle as plugin name" — valid.
	require.NoError(t, validatePluginName(""))

	// Same allowed alphabet as handle: Unicode letters, digits, _, -.
	require.NoError(t, validatePluginName("reviewer"))
	require.NoError(t, validatePluginName("script_v1"))
	require.NoError(t, validatePluginName("my-agent"))
	require.NoError(t, validatePluginName("脚本"))

	// Rejections.
	require.Error(t, validatePluginName(strings.Repeat("a", 65)),
		"max length is 64")
	require.Error(t, validatePluginName("with space"))
	require.Error(t, validatePluginName("a@b"))
	require.Error(t, validatePluginName("../etc"),
		"path-traversal segments must be rejected even though . is normally allowed nowhere")
}
