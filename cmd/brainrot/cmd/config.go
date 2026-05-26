package cmd

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// configFile is the on-disk layout of ~/.brainrot/cli.json. Fields are
// snake_case to match the rest of the brainrot API.
//
// Token is the only field considered sensitive. The whole file is written
// with 0600 perms; we never log the token. PAT plaintext is unrecoverable
// after creation (the server only stores sha256), so a typo means re-mint.
type configFile struct {
	Server    string `json:"server,omitempty"`
	Token     string `json:"token,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// loadConfig reads ~/.brainrot/cli.json. A missing file is not an error —
// CLI flags / env can still satisfy the credential requirements.
func loadConfig() (configFile, error) {
	p, err := configPath()
	if err != nil {
		return configFile{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return configFile{}, nil
		}
		return configFile{}, err
	}
	var c configFile
	if err := json.Unmarshal(b, &c); err != nil {
		return configFile{}, err
	}
	return c, nil
}

// saveConfig atomically writes ~/.brainrot/cli.json with 0600 perms.
// Atomic via write-temp + rename so we don't half-write on crash.
func saveConfig(c configFile) error {
	p, err := configPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func configPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	// Dot-prefix for consistency with multica / claude / similar tools,
	// works on Windows too (Windows treats hidden via attrib).
	return filepath.Join(home, ".brainrot", "cli.json"), nil
}
