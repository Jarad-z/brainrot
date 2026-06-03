package service

import (
	"encoding/json"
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

// validateCommands / validateSubagents share validateSkills's test matrix.
// We don't re-prove the regex (already covered there) — only the new
// constraints: separate count/byte caps, case-insensitive uniqueness.

func TestValidateCommands_RejectsCountAboveLimit(t *testing.T) {
	in := make([]CommandInput, commandsMaxCount+1)
	for i := range in {
		in[i] = CommandInput{Name: fmt.Sprintf("c%d", i), Content: "x"}
	}
	err := validateCommands(in)
	require.ErrorContains(t, err, "上限")
}

func TestValidateCommands_RejectsDupe(t *testing.T) {
	// Two identical lowercase names — case-insensitive dedupe runs on
	// strings.ToLower, but since the regex itself bans uppercase, the
	// duplicate path is only reachable via exact-match names.
	err := validateCommands([]CommandInput{
		{Name: "ship", Content: "a"},
		{Name: "ship", Content: "b"},
	})
	require.ErrorContains(t, err, "重名")
}

func TestValidateCommands_RejectsOversizeContent(t *testing.T) {
	big := strings.Repeat("x", commandContentMaxBytes+1)
	err := validateCommands([]CommandInput{{Name: "ship", Content: big}})
	require.ErrorContains(t, err, "上限")
}

func TestValidateCommands_AllowsEmpty(t *testing.T) {
	require.NoError(t, validateCommands(nil))
	require.NoError(t, validateCommands([]CommandInput{}))
}

func TestValidateSubagents_RejectsDupe(t *testing.T) {
	err := validateSubagents([]SubagentInput{
		{Name: "checker", Content: "a"},
		{Name: "checker", Content: "b"},
	})
	require.ErrorContains(t, err, "重名")
}

func TestValidateHooks_AcceptsEmptyAndObject(t *testing.T) {
	require.NoError(t, validateHooks(nil))
	require.NoError(t, validateHooks(json.RawMessage("{}")))
	require.NoError(t, validateHooks(json.RawMessage(`{"PostToolUse":[]}`)))
}

func TestValidateHooks_RejectsNonObject(t *testing.T) {
	require.Error(t, validateHooks(json.RawMessage(`[]`)))
	require.Error(t, validateHooks(json.RawMessage(`"string"`)))
	require.Error(t, validateHooks(json.RawMessage(`42`)))
	require.Error(t, validateHooks(json.RawMessage(`not-json`)))
}

func TestValidateHooks_RejectsAboveByteLimit(t *testing.T) {
	// Inflate via a single oversized key — easier than building a real
	// hooks tree this large.
	raw := []byte(`{"k":"` + strings.Repeat("x", hooksMaxBytes) + `"}`)
	err := validateHooks(json.RawMessage(raw))
	require.ErrorContains(t, err, "上限")
}

func TestMarshalHooksJSON_DefaultsToEmptyObject(t *testing.T) {
	require.Equal(t, []byte("{}"), marshalHooksJSON(nil))
	require.Equal(t, []byte("{}"), marshalHooksJSON(json.RawMessage{}))
}

func TestMarshalHooksJSON_PreservesNonEmpty(t *testing.T) {
	raw := json.RawMessage(`{"PostToolUse":[{"matcher":"Edit"}]}`)
	require.Equal(t, []byte(raw), marshalHooksJSON(raw))
}

func TestValidateMCPConfig_AllowsCanonicalShapes(t *testing.T) {
	// nil/empty.
	require.NoError(t, validateMCPConfig(nil))
	require.NoError(t, validateMCPConfig(map[string]any{}))
	// Wrapped.
	require.NoError(t, validateMCPConfig(map[string]any{
		"mcpServers": map[string]any{"fs": map[string]any{"command": "x"}},
	}))
	// Bare server map.
	require.NoError(t, validateMCPConfig(map[string]any{
		"fs":  map[string]any{"command": "x"},
		"git": map[string]any{"command": "y"},
	}))
}

func TestValidateMCPConfig_RejectsMixed(t *testing.T) {
	err := validateMCPConfig(map[string]any{
		"mcpServers": map[string]any{"fs": map[string]any{}},
		"otherKey":   "x",
	})
	require.ErrorContains(t, err, "mcpServers")
}

func TestValidateCommands_RejectsWindowsReservedName(t *testing.T) {
	for _, bad := range []string{"con", "prn", "aux", "nul", "com1", "lpt1"} {
		err := validateCommands([]CommandInput{{Name: bad, Content: "x"}})
		require.ErrorContains(t, err, "Windows", "name=%q must be rejected", bad)
	}
}

func TestValidateSubagents_RejectsWindowsReservedName(t *testing.T) {
	err := validateSubagents([]SubagentInput{{Name: "nul", Content: "x"}})
	require.ErrorContains(t, err, "Windows")
}

func TestValidateModel(t *testing.T) {
	// Empty = "no model pin" → textOrNull stores NULL, daemon drops the flag.
	require.NoError(t, validateModel(""))

	// Real aliases the daemon actually passes to `claude --model`.
	require.NoError(t, validateModel("claude-opus-4-7"))
	require.NoError(t, validateModel("claude-3.5-sonnet"))
	require.NoError(t, validateModel("anthropic.claude:v1"))
	require.NoError(t, validateModel("Sonnet"))
	require.NoError(t, validateModel("model_1"))

	// Leading `-` must be rejected — the whole point of the validator is
	// that the value can never be parsed as a separate CLI flag.
	require.Error(t, validateModel("-rf"))
	require.Error(t, validateModel("--dangerously-skip-permissions"))

	// Other first-char punctuation is likewise rejected (first char must be
	// alphanumeric).
	require.Error(t, validateModel(".hidden"))
	require.Error(t, validateModel(":scoped"))
	require.Error(t, validateModel("_under"))

	// Charset violations anywhere in the string.
	require.Error(t, validateModel("with space"))
	require.Error(t, validateModel("a/b"))
	require.Error(t, validateModel("a;b"))
	require.Error(t, validateModel("a$b"))
	require.Error(t, validateModel("模型"))

	// Length: 64 chars exactly = pass, 65 = fail (limit is the {0,63}
	// quantifier after the mandatory first char → 64 total).
	require.NoError(t, validateModel("a"+strings.Repeat("b", 63)))
	require.Error(t, validateModel("a"+strings.Repeat("b", 64)))
}

func TestIsEmptyJSONObject(t *testing.T) {
	require.True(t, isEmptyJSONObject([]byte("{}")))
	require.True(t, isEmptyJSONObject([]byte("  {  } ")))
	require.True(t, isEmptyJSONObject([]byte("\t{\n}\r\n")))
	require.False(t, isEmptyJSONObject([]byte(`{"a":1}`)))
	require.False(t, isEmptyJSONObject([]byte("[]")))
	require.False(t, isEmptyJSONObject(nil))
	require.False(t, isEmptyJSONObject([]byte("")))
}
