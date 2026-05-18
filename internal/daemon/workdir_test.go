package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func TestGC_RemovesOldCardAgentDirs(t *testing.T) {
	d, root := newTestDaemon(t)
	d.Cfg.WorkdirRetention = time.Hour

	oldTime := time.Now().Add(-2 * time.Hour)
	for i := 0; i < 60; i++ {
		card := uuid.New().String()[:8]
		agent := uuid.New().String()[:8]
		dir := filepath.Join(root, card, agent)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(dir, oldTime, oldTime)
	}
	recent := filepath.Join(root, "recentca", "recentag")
	if err := os.MkdirAll(recent, 0o755); err != nil {
		t.Fatal(err)
	}

	d.gcOnce()

	if _, err := os.Stat(recent); err != nil {
		t.Errorf("recent dir was unexpectedly removed: %v", err)
	}
	cards, _ := os.ReadDir(root)
	totalAgents := 0
	for _, c := range cards {
		if !c.IsDir() {
			continue
		}
		ags, _ := os.ReadDir(filepath.Join(root, c.Name()))
		for _, a := range ags {
			if a.IsDir() {
				totalAgents++
			}
		}
	}
	// 60 old + 1 recent. GC keeps 50 newest unconditionally; the rest are
	// candidates if mtime < cutoff (oldTime is 2h ago, retention is 1h → all
	// 60 old dirs are past cutoff). So 11 should be removed.
	if totalAgents >= 61 {
		t.Errorf("expected GC to remove some dirs, still have %d", totalAgents)
	}
	if totalAgents < 50 {
		t.Errorf("GC removed too many dirs: %d remaining (should keep at least 50)", totalAgents)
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

	// Concurrently attempt a second prepareWorkdir while first holds the lock.
	// Then release the first lock — the second attempt should succeed within
	// the prepareWorkdir retry window (default 10s, see workdir.go).
	type result struct {
		wd  string
		err error
	}
	done := make(chan result, 1)
	go func() {
		wd2, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
		done <- result{wd: wd2, err: err}
	}()

	// Give the goroutine a moment to try once and be blocked in the retry loop.
	time.Sleep(300 * time.Millisecond)
	select {
	case r := <-done:
		t.Fatalf("second prepareWorkdir returned before first lock released: wd=%s err=%v", r.wd, r.err)
	default:
	}

	releaseWorkdirLock(wd1)

	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("second prepareWorkdir failed after first released: %v", r.err)
		}
		releaseWorkdirLock(r.wd)
	case <-time.After(5 * time.Second):
		t.Fatal("second prepareWorkdir did not acquire lock within 5s of release")
	}
}

func TestScanNewFiles_OnlyDiffSinceSnapshot(t *testing.T) {
	d, _ := newTestDaemon(t)
	cardID := uuid.New()
	agentID := uuid.New()
	wd, err := d.prepareWorkdir(uuid.New(), cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWorkdirLock(wd)

	if err := os.WriteFile(filepath.Join(wd, "old.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	before, err := snapshotWorkdir(wd)
	if err != nil {
		t.Fatal(err)
	}

	// Give mtime a chance to differ on filesystems with coarse timestamp
	// resolution (NTFS is ~100ns but some FS coalesce to 1-2s).
	time.Sleep(10 * time.Millisecond)

	if err := os.WriteFile(filepath.Join(wd, "new.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd, "old.txt"), []byte("modified-longer"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := d.scanNewFiles(wd, before)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, p := range files {
		got[filepath.Base(p)] = true
	}
	if !got["new.txt"] {
		t.Error("new.txt should be in diff")
	}
	if !got["old.txt"] {
		t.Error("old.txt (modified) should be in diff")
	}
}

func TestScanNewFiles_SkipsClaudeHomeAndDotFiles(t *testing.T) {
	d, _ := newTestDaemon(t)
	wd, err := d.prepareWorkdir(uuid.New(), uuid.New(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWorkdirLock(wd)

	before, _ := snapshotWorkdir(wd)

	must := []string{
		filepath.Join(wd, ".claude_home", ".claude", "projects", "sess_xxx.jsonl"),
		filepath.Join(wd, ".hidden"),
		filepath.Join(wd, "inputs", "asset.bin"),
	}
	for _, p := range must {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(wd, "result.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := d.scanNewFiles(wd, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range files {
		rel, _ := filepath.Rel(wd, p)
		rel = filepath.ToSlash(rel)
		if rel == "result.txt" {
			continue
		}
		// .brainrot_lock is created by acquireWorkdirLock — it MUST be skipped
		if rel == ".brainrot_lock" {
			t.Errorf("scanNewFiles must skip .brainrot_lock, got: %s", rel)
			continue
		}
		t.Errorf("scanNewFiles returned excluded path: %s", rel)
	}
	hasResult := false
	for _, p := range files {
		if filepath.Base(p) == "result.txt" {
			hasResult = true
		}
	}
	if !hasResult {
		t.Error("result.txt should be in scan output")
	}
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
