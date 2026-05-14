package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// WriteMCPConfig writes the per-agent MCP config to <workdir>/.mcp.json.
// Returns the relative path "--mcp-config" should reference.
func WriteMCPConfig(workdir string, cfg map[string]any) (string, error) {
	if len(cfg) == 0 {
		return "", nil
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(workdir, ".mcp.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return "", err
	}
	return ".mcp.json", nil
}
