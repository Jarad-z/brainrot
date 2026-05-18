package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func newTestDaemon(t *testing.T) (*Daemon, string) {
	t.Helper()
	root, err := os.MkdirTemp("", "brainrot-wd-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return &Daemon{Cfg: Config{WorkdirRoot: root}}, root
}

func TestPrepareWorkdir_PathIsCardSlashAgent(t *testing.T) {
	d, root := newTestDaemon(t)
	runID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd, err := d.prepareWorkdir(runID, cardID, agentID)
	if err != nil {
		t.Fatalf("prepareWorkdir: %v", err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd) })

	cardShort := cardID.String()[:8]
	agentShort := agentID.String()[:8]
	want := filepath.Join(root, cardShort, agentShort, "workdir")
	if wd != want {
		t.Errorf("workdir path:\n got  %s\n want %s", wd, want)
	}
	if !strings.Contains(wd, cardShort) || !strings.Contains(wd, agentShort) {
		t.Error("path must contain both card and agent shortIDs")
	}
}

func TestPrepareWorkdir_ReusesSameDirAcrossRuns(t *testing.T) {
	d, _ := newTestDaemon(t)
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd1, "marker.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseWorkdirLock(wd1)

	wd2, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd2) })

	if wd1 != wd2 {
		t.Errorf("same (card,agent) should reuse workdir: %s != %s", wd1, wd2)
	}
	if _, err := os.Stat(filepath.Join(wd2, "marker.txt")); err != nil {
		t.Errorf("marker.txt should persist across runs: %v", err)
	}
}

func TestPrepareWorkdir_LockBlocksConcurrent(t *testing.T) {
	d, _ := newTestDaemon(t)
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err == nil {
		releaseWorkdirLock(wd1)
		t.Fatal("second prepareWorkdir on same (card,agent) should fail while first holds the lock")
	}
	releaseWorkdirLock(wd1)
	wd2, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	releaseWorkdirLock(wd2)
}

func TestPrepareWorkdir_InputsAlwaysFresh(t *testing.T) {
	d, _ := newTestDaemon(t)
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(wd1, "inputs", "stale.txt")
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseWorkdirLock(wd1)

	wd2, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd2) })

	if _, err := os.Stat(filepath.Join(wd2, "inputs", "stale.txt")); !os.IsNotExist(err) {
		t.Errorf("inputs/ should be wiped per run, but stale.txt survived: %v", err)
	}
}
