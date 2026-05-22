package daemon

import (
	"context"
	"fmt"
	"os"
	"runtime"

	"github.com/google/uuid"
)

// Register exchanges installToken for runtime credentials and persists to config.
// Caller is responsible for picking config path (typically ~/.brainrot/daemon.yaml).
//
// workdirRoot, if non-empty, overrides the default WorkdirRoot in the persisted
// config. This is how desktop spawns multiple daemons on one machine — each gets
// its own config + workdir tree keyed by workspace id.
func Register(ctx context.Context, configPath string, serverURL, installToken, name, workdirRoot string) error {
	c := NewClient(serverURL, uuid.Nil, "")
	host, _ := os.Hostname()
	id, secret, err := c.Register(ctx, installToken, host, runtime.GOOS, runtime.GOARCH, name)
	if err != nil {
		return fmt.Errorf("register: %w", err)
	}
	cfg := DefaultConfig()
	if existing, err := LoadConfig(configPath); err == nil {
		cfg = existing
	}
	cfg.ServerURL = serverURL
	cfg.RuntimeID = id.String()
	cfg.RuntimeSecret = secret
	if workdirRoot != "" {
		cfg.WorkdirRoot = workdirRoot
	}
	return SaveConfig(configPath, cfg)
}
