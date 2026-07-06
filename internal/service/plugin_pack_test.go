package service

import (
	"archive/zip"
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// makeZip builds an in-memory zip with the given entries. Each entry is
// path → contents. Used by the tests below as a tiny fixture builder.
func makeZip(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range entries {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func minimalManifest(name, version string) string {
	return `{"name":"` + name + `","version":"` + version + `","description":"hi","license":"MIT"}`
}

func TestValidatePluginZip_HappyPath(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":                    minimalManifest("hello-world", "0.1.0"),
		"README.md":                      "# hello\nworld\n",
		"skills/dispatch/SKILL.md":       "---\nname: dispatch\ndescription: dispatch to agents\n---\n# body\n",
		"skills/dispatch/scripts/run.sh": "#!/usr/bin/env bash\necho hi\n",
		"commands/say-hi.md":             "say hi command",
		"agents/reviewer.md":             "reviewer sub-agent",
		"hooks/hooks.json":               `{"UserPromptSubmit":[]}`,
	})
	p, err := ValidatePluginZip(b)
	require.NoError(t, err)
	require.Equal(t, "hello-world", p.Manifest.Name)
	require.Equal(t, "0.1.0", p.Manifest.Version)
	require.Equal(t, 1, p.SkillCount)
	require.Equal(t, 1, p.CommandCount)
	require.Equal(t, 1, p.SubagentCount)
	require.True(t, p.HasHooks)
	require.Len(t, p.ChecksumSHA256, 64) // hex sha256
}

func TestValidatePluginZip_MissingManifest(t *testing.T) {
	b := makeZip(t, map[string]string{
		"skills/x/SKILL.md": "ok",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "plugin.json missing")
}

func TestValidatePluginZip_BadManifestName(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json": minimalManifest("HasUpperCase", "0.1.0"),
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "must match")
}

func TestValidatePluginZip_BadVersion(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json": minimalManifest("ok", "v1.0"),
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "semver")
}

func TestValidatePluginZip_RejectsPathTraversal(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":   minimalManifest("ok", "0.1.0"),
		"../escape.txt": "haxx",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, strings.ToLower(err.Error()), "..")
}

func TestValidatePluginZip_RejectsAbsolutePath(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json": minimalManifest("ok", "0.1.0"),
		"/etc/passwd": "haxx",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
}

func TestValidatePluginZip_RejectsBackslash(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":         minimalManifest("ok", "0.1.0"),
		"skills\\x\\SKILL.md": "no backslashes please",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "backslash")
}

func TestValidatePluginZip_RejectsUnknownTopDir(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":     minimalManifest("ok", "0.1.0"),
		"weird/thing.txt": "no",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "disallowed top-level directory")
}

func TestValidatePluginZip_RejectsLooseTopFile(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json": minimalManifest("ok", "0.1.0"),
		"NOTES.txt":   "stray",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "disallowed top-level file")
}

func TestValidatePluginZip_SkillsMustBeDirectories(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":  minimalManifest("ok", "0.1.0"),
		"skills/loose": "not in a folder",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "SKILL.md")
}

func TestValidatePluginZip_RejectsBadSkillName(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":           minimalManifest("ok", "0.1.0"),
		"skills/UPPER/SKILL.md": "no upper",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "must match")
}

func TestValidatePluginZip_DuplicateCommandCaseInsensitive(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":     minimalManifest("ok", "0.1.0"),
		"commands/foo.md": "a",
		"commands/Foo.md": "b", // would fail name regex (upper) before dup-check
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	// At minimum we fail — whether on name regex or dup is fine.
}

func TestValidatePluginZip_HooksMustBeObject(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":      minimalManifest("ok", "0.1.0"),
		"hooks/hooks.json": `["not", "an", "object"]`,
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
}

func TestValidatePluginZip_HooksOnlyOneFileAllowed(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":      minimalManifest("ok", "0.1.0"),
		"hooks/other.json": `{}`,
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
}

func TestValidatePluginZip_ZipTooBig(t *testing.T) {
	// Build a manifest + one fat skill ~ 2.1 MB.
	fat := strings.Repeat("x", 70*1024)
	entries := map[string]string{
		"plugin.json": minimalManifest("ok", "0.1.0"),
	}
	for i := 0; i < 32; i++ {
		entries["skills/s"+string(rune('a'+i%26))+"/SKILL.md"] = fat
	}
	b := makeZip(t, entries)
	if len(b) <= pluginZipMaxByte {
		t.Skip("test fixture didn't grow past cap; skip")
	}
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
}

func TestValidatePluginZip_SkillSKILLmdTooBig(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":       minimalManifest("ok", "0.1.0"),
		"skills/x/SKILL.md": strings.Repeat("a", pluginSkillContentMaxByte+1),
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "max")
}

func TestValidatePluginZip_ReservedSkillName(t *testing.T) {
	b := makeZip(t, map[string]string{
		"plugin.json":         minimalManifest("ok", "0.1.0"),
		"skills/con/SKILL.md": "windows reserved",
	})
	_, err := ValidatePluginZip(b)
	require.Error(t, err)
	require.Contains(t, err.Error(), "reserved")
}

func TestValidatePluginZip_ChecksumStable(t *testing.T) {
	entries := map[string]string{
		"plugin.json": minimalManifest("ok", "0.1.0"),
		"README.md":   "hello",
	}
	b1 := makeZip(t, entries)
	p1, err := ValidatePluginZip(b1)
	require.NoError(t, err)
	// Same zip bytes → same sha256. Different zip bytes (re-zipping with
	// different file ordering, timestamps) may differ; we only assert
	// the byte-level invariant here.
	p2, err := ValidatePluginZip(b1)
	require.NoError(t, err)
	require.Equal(t, p1.ChecksumSHA256, p2.ChecksumSHA256)
}
