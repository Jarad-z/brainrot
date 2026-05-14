package service

import (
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

func TestValidateHandle_Cases(t *testing.T) {
	require.NoError(t, validateHandle("script_v1"))
	require.NoError(t, validateHandle("脚本"))
	require.Error(t, validateHandle(""))
	require.Error(t, validateHandle("with space"))
	require.Error(t, validateHandle("a@b"))
}
