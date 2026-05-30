package service

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCanonicalManifest_StableAndStripsSecrets(t *testing.T) {
	m := &TemplateManifest{
		Schema:  1,
		Project: ManifestProject{Name: "Demo", Description: "d"},
		Agents: []ManifestAgent{{
			Handle:       "writer",
			Name:         "Writer",
			Instructions: "do things",
			CustomArgs:   json.RawMessage(`["--flag"]`),
			// secrets that MUST be stripped before serialize:
			customEnv: json.RawMessage(`{"ANTHROPIC_API_KEY":"sk-xxx"}`),
			mcpConfig: json.RawMessage(`{"mcpServers":{"x":{"env":{"TOKEN":"t"}}}}`),
		}},
	}
	b1, err := CanonicalManifestBytes(m)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := CanonicalManifestBytes(m)
	if string(b1) != string(b2) {
		t.Fatal("canonical bytes not stable across calls")
	}
	if strings.Contains(string(b1), "sk-xxx") || strings.Contains(string(b1), "ANTHROPIC_API_KEY") {
		t.Fatal("custom_env leaked into manifest")
	}
	if strings.Contains(string(b1), "TOKEN") || strings.Contains(string(b1), "mcpServers") {
		t.Fatal("mcp_config leaked into manifest")
	}
	sum := ChecksumSHA256(b1)
	if len(sum) != 64 {
		t.Fatalf("expected 64-hex sha256, got %d chars", len(sum))
	}
}
