package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// TestCleanupLegacyLayout_RemovesOldDirs asserts the one-time startup cleanup
// removes pre-refactor layout residue. The OLD layout put card workdirs at
// <root>/<ws8>_<card8>/<agent8>/workdir and (even older) <root>/<card8>/...;
// neither is produced anymore. They are top-level dirs NOT starting with "_".
func TestCleanupLegacyLayout_RemovesOldDirs(t *testing.T) {
	d, root := newTestDaemon(t)

	// Legacy ws_card style and bare-short style dirs.
	legacy := []string{
		filepath.Join(root, "65fc698e_0c1bd78a", "944b2efe", "workdir"),
		filepath.Join(root, "844c15ce"),
		filepath.Join(root, "b6606d12", "stuff"),
	}
	for _, p := range legacy {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	d.cleanupLegacyLayout()

	for _, top := range []string{"65fc698e_0c1bd78a", "844c15ce", "b6606d12"} {
		if _, err := os.Stat(filepath.Join(root, top)); !os.IsNotExist(err) {
			t.Errorf("legacy top-level dir %q should be removed, but it survived", top)
		}
	}
}

// TestCleanupLegacyLayout_PreservesCurrentLayout asserts the cleanup never
// touches the current layout (_projects/, _plugins/) or the sentinel.
func TestCleanupLegacyLayout_PreservesCurrentLayout(t *testing.T) {
	d, root := newTestDaemon(t)

	keep := []string{
		filepath.Join(root, "_projects", uuid.New().String(), "cards", "abcd1234"),
		filepath.Join(root, "_plugins"),
		filepath.Join(root, "_projects", uuid.New().String(), "assets"),
	}
	for _, p := range keep {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	d.cleanupLegacyLayout()

	for _, p := range keep {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("current-layout dir %q must be preserved: %v", p, err)
		}
	}
}

// TestCleanupLegacyLayout_Idempotent asserts running cleanup twice is safe and
// that, after the first run writes the sentinel, a later legacy dir created
// out-of-band is NOT swept (cleanup only runs its destructive pass once).
func TestCleanupLegacyLayout_Idempotent(t *testing.T) {
	d, root := newTestDaemon(t)

	if err := os.MkdirAll(filepath.Join(root, "old1_old2", "ag"), 0o755); err != nil {
		t.Fatal(err)
	}
	d.cleanupLegacyLayout() // sweeps old1_old2, writes sentinel

	// Sentinel should now exist.
	if _, err := os.Stat(filepath.Join(root, ".migrated-v2")); err != nil {
		t.Fatalf("sentinel should be written after first cleanup: %v", err)
	}

	// A legacy-looking dir appearing AFTER the sentinel must be left alone —
	// the destructive pass only runs once, so we never risk nuking something
	// a user intentionally placed later.
	if err := os.MkdirAll(filepath.Join(root, "later_dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	d.cleanupLegacyLayout() // no-op due to sentinel

	if _, err := os.Stat(filepath.Join(root, "later_dir")); err != nil {
		t.Errorf("post-sentinel dir must not be swept by an idempotent re-run: %v", err)
	}
}
