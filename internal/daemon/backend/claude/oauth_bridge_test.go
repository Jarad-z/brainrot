package claude

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadOAuthAccessToken_HappyPath(t *testing.T) {
	dir := t.TempDir()
	credsPath := filepath.Join(dir, ".credentials.json")
	require.NoError(t, os.WriteFile(credsPath, []byte(
		`{"claudeAiOauth":{"accessToken":"sk-ant-oat01-ABCDEF","refreshToken":"sk-ant-ort01-XYZ","expiresAt":9999999999999}}`,
	), 0o600))

	tok, err := readOAuthAccessToken(credsPath)
	require.NoError(t, err)
	require.Equal(t, "sk-ant-oat01-ABCDEF", tok)
}

func TestReadOAuthAccessToken_MissingFile(t *testing.T) {
	_, err := readOAuthAccessToken(filepath.Join(t.TempDir(), "does-not-exist.json"))
	require.Error(t, err,
		"missing credentials file should error so caller can decide to skip injection")
}

func TestReadOAuthAccessToken_MalformedJSON(t *testing.T) {
	dir := t.TempDir()
	credsPath := filepath.Join(dir, ".credentials.json")
	require.NoError(t, os.WriteFile(credsPath, []byte(`not json`), 0o600))

	_, err := readOAuthAccessToken(credsPath)
	require.Error(t, err)
}

func TestReadOAuthAccessToken_MissingOAuthSection(t *testing.T) {
	dir := t.TempDir()
	credsPath := filepath.Join(dir, ".credentials.json")
	// Valid JSON but no claudeAiOauth key — operator may be on Bedrock/Vertex.
	require.NoError(t, os.WriteFile(credsPath, []byte(`{"someOther":"thing"}`), 0o600))

	_, err := readOAuthAccessToken(credsPath)
	require.Error(t, err)
}

func TestReadOAuthAccessToken_EmptyAccessToken(t *testing.T) {
	dir := t.TempDir()
	credsPath := filepath.Join(dir, ".credentials.json")
	require.NoError(t, os.WriteFile(credsPath, []byte(
		`{"claudeAiOauth":{"accessToken":"","refreshToken":"x"}}`,
	), 0o600))

	_, err := readOAuthAccessToken(credsPath)
	require.Error(t, err, "empty accessToken must be treated as missing")
}

func TestEnvHasKey(t *testing.T) {
	env := []string{"FOO=1", "BAR=2", "ANTHROPIC_API_KEY=existing"}
	require.True(t, envHasKey(env, "ANTHROPIC_API_KEY"))
	require.True(t, envHasKey(env, "FOO"))
	require.False(t, envHasKey(env, "BAZ"))
	require.False(t, envHasKey(env, "ANTHROPIC_API_KE"),
		"prefix match must be on full KEY= boundary, not substring")
}
