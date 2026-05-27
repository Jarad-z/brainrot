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

func TestPrependPathDir_UpperCase(t *testing.T) {
	env := []string{"FOO=1", "PATH=/usr/bin:/bin", "BAR=2"}
	out := prependPathDir(env, "/opt/brainrot")
	require.Equal(t, []string{"FOO=1", "PATH=/opt/brainrot" + string(os.PathListSeparator) + "/usr/bin:/bin", "BAR=2"}, out)
}

func TestPrependPathDir_WindowsMixedCase(t *testing.T) {
	// Windows's os.Environ() returns the variable as `Path`, not `PATH`.
	// Our helper must still find and patch it.
	env := []string{"FOO=1", `Path=C:\Windows;C:\Windows\System32`, "BAR=2"}
	out := prependPathDir(env, `C:\brainrot`)
	require.Len(t, out, 3)
	require.Equal(t, "FOO=1", out[0])
	require.Equal(t, "BAR=2", out[2])
	// Original casing preserved, new dir prepended with the OS separator.
	require.Equal(t, `Path=C:\brainrot`+string(os.PathListSeparator)+`C:\Windows;C:\Windows\System32`, out[1])
}

func TestPrependPathDir_NoExistingPath(t *testing.T) {
	env := []string{"FOO=1", "BAR=2"}
	out := prependPathDir(env, "/opt/brainrot")
	require.Equal(t, []string{"FOO=1", "BAR=2", "PATH=/opt/brainrot"}, out)
}

func TestResolveBrainrotBin_EnvOverride(t *testing.T) {
	// Create a real file so the Stat check inside resolveBrainrotBin passes.
	dir := t.TempDir()
	override := filepath.Join(dir, "brainrot-override")
	require.NoError(t, os.WriteFile(override, []byte("fake"), 0o755))

	t.Setenv("BRAINROT_CLI_BIN", override)
	require.Equal(t, override, resolveBrainrotBin())
}

func TestResolveBrainrotBin_EnvOverride_MissingFalsThrough(t *testing.T) {
	// A bogus env value should not short-circuit — we should fall through
	// to LookPath / the sibling fallback instead of returning the bogus path.
	t.Setenv("BRAINROT_CLI_BIN", filepath.Join(t.TempDir(), "does-not-exist"))
	got := resolveBrainrotBin()
	if got != "" {
		// Resolution succeeded via LookPath or sibling fallback — whatever
		// path it found, it must not be the bogus one we passed in.
		require.NotContains(t, got, "does-not-exist")
	}
}

func TestResolveBrainrotBin_EnvOverride_DirectoryRejected(t *testing.T) {
	// A directory satisfies os.Stat but must NOT be accepted — the caller
	// takes filepath.Dir() of the result to build a PATH entry, so returning
	// a directory would silently prepend its parent (subtle, hard to debug).
	dir := t.TempDir()
	t.Setenv("BRAINROT_CLI_BIN", dir)
	got := resolveBrainrotBin()
	require.NotEqual(t, dir, got, "directory must not be returned as brainrot bin path")
}

func TestPrependPathDir_EmptyDirIsNoop(t *testing.T) {
	// Empty dir would prepend an empty path entry — on Windows that means
	// the current directory, a search-path injection vector. Helper must
	// reject this even if every current caller already guards.
	env := []string{"FOO=1", "PATH=/usr/bin", "BAR=2"}
	out := prependPathDir(env, "")
	require.Equal(t, env, out, "empty dir must leave env untouched")
}
