package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"gopkg.in/yaml.v3"
)

type Config struct {
	ServerURL         string        `yaml:"server_url"`
	RuntimeID         string        `yaml:"runtime_id"`
	RuntimeSecret     string        `yaml:"runtime_secret"`
	Capacity          int32         `yaml:"capacity"`
	WorkdirRoot       string        `yaml:"workdir_root"`
	PollInterval      time.Duration `yaml:"poll_interval"`
	HeartbeatInterval time.Duration `yaml:"heartbeat_interval"`
	WorkdirRetention  time.Duration `yaml:"workdir_retention"`
	LogLevel          string        `yaml:"log_level"`
}

func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Capacity:          4,
		WorkdirRoot:       filepath.Join(home, ".brainrot", "workspaces"),
		PollInterval:      3 * time.Second,
		HeartbeatInterval: 15 * time.Second,
		WorkdirRetention:  7 * 24 * time.Hour,
		LogLevel:          "info",
	}
}

func LoadConfig(path string) (Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	cfg := DefaultConfig()
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return Config{}, err
	}
	if cfg.ServerURL == "" {
		return Config{}, errors.New("config: server_url required")
	}
	return cfg, nil
}

func SaveConfig(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := yaml.Marshal(&cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

func (c Config) IsRegistered() bool {
	if c.RuntimeID == "" || c.RuntimeSecret == "" {
		return false
	}
	_, err := uuid.Parse(c.RuntimeID)
	return err == nil
}
