package service

import (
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

func TestValidateHandle_Cases(t *testing.T) {
	require.NoError(t, validateHandle("script_v1"))
	require.NoError(t, validateHandle("脚本"))
	require.Error(t, validateHandle(""))
	require.Error(t, validateHandle("with space"))
	require.Error(t, validateHandle("a@b"))
}
