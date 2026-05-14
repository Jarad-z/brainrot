package daemon

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConfig_SaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.yaml")
	cfg := DefaultConfig()
	cfg.ServerURL = "http://localhost:8080"
	cfg.RuntimeID = "11111111-1111-1111-1111-111111111111"
	cfg.RuntimeSecret = "brt_test"

	require.NoError(t, SaveConfig(path, cfg))
	got, err := LoadConfig(path)
	require.NoError(t, err)
	require.Equal(t, cfg.ServerURL, got.ServerURL)
	require.Equal(t, cfg.RuntimeID, got.RuntimeID)
	require.True(t, got.IsRegistered())
}

func TestConfig_LoadRejectsMissingServerURL(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.yaml")
	require.NoError(t, SaveConfig(path, DefaultConfig()))
	_, err := LoadConfig(path)
	require.Error(t, err)
}
