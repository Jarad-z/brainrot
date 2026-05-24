package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func TestPrepareWorkdir_PathIsWsCardSlashAgent(t *testing.T) {
	d, root := newTestDaemon(t)
	runID := uuid.New()
	wsID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd, err := d.prepareWorkdir(context.Background(), runID, wsID, cardID, agentID)
	if err != nil {
		t.Fatalf("prepareWorkdir: %v", err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd) })

	wsShort := wsID.String()[:8]
	cardShort := cardID.String()[:8]
	agentShort := agentID.String()[:8]
	want := filepath.Join(root, wsShort+"_"+cardShort, agentShort, "workdir")
	if wd != want {
		t.Errorf("workdir path:\n got  %s\n want %s", wd, want)
	}
	if !strings.Contains(wd, wsShort) || !strings.Contains(wd, cardShort) || !strings.Contains(wd, agentShort) {
		t.Error("path must contain ws, card, and agent shortIDs")
	}
}

func TestPrepareWorkdir_ReusesSameDirAcrossRuns(t *testing.T) {
	d, _ := newTestDaemon(t)
	wsID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd1, "marker.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseWorkdirLock(wd1)

	wd2, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, cardID, agentID)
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
		ws := uuid.New().String()[:8]
		card := uuid.New().String()[:8]
		agent := uuid.New().String()[:8]
		dir := filepath.Join(root, ws+"_"+card, agent)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(dir, oldTime, oldTime)
	}
	recent := filepath.Join(root, "recentws_recentca", "recentag")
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
	wsID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}

	// Concurrently attempt a second prepareWorkdir while first holds the lock.
	// Then release the first lock — the second attempt should succeed within
	// the prepareWorkdir retry window (default 10s, see workdir.go).
	//
	// The second goroutine signals `started` once just before entering
	// prepareWorkdir. We then poll for a generous window to confirm the
	// goroutine is blocked in retry (i.e. `done` is still empty) — this is
	// more robust on slow / overloaded CI than a fixed sleep, because it
	// gives the scheduler enough time to actually schedule the goroutine
	// without making the test slower in the common case.
	type result struct {
		wd  string
		err error
	}
	done := make(chan result, 1)
	started := make(chan struct{})
	var startOnce sync.Once
	go func() {
		startOnce.Do(func() { close(started) })
		wd2, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, cardID, agentID)
		done <- result{wd: wd2, err: err}
	}()

	<-started
	// Now wait long enough for the goroutine to fail at least one acquire
	// and enter its 100ms backoff. We're checking the LOCK works — so the
	// success criterion is "done is still empty after a generous window".
	// Use a polling deadline rather than a single sleep: on a healthy
	// machine this returns immediately at each tick; on a slow CI it gets
	// a few extra ticks to absorb scheduling jitter.
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		select {
		case r := <-done:
			t.Fatalf("second prepareWorkdir returned before first lock released: wd=%s err=%v", r.wd, r.err)
		case <-time.After(50 * time.Millisecond):
		}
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

func TestPrepareWorkdir_LockRetryRespectsCtx(t *testing.T) {
	d, _ := newTestDaemon(t)
	wsID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWorkdirLock(wd1)

	// Cancellable ctx — cancel it while the second prepareWorkdir is in
	// its retry loop. The call must return promptly with ctx.Err wrapped,
	// not wait the full 10s timeout.
	ctx, cancel := context.WithCancel(context.Background())

	type result struct {
		err     error
		elapsed time.Duration
	}
	done := make(chan result, 1)
	go func() {
		t0 := time.Now()
		_, err := d.prepareWorkdir(ctx, uuid.New(), wsID, cardID, agentID)
		done <- result{err: err, elapsed: time.Since(t0)}
	}()

	// Let the goroutine reach the retry loop, then cancel.
	time.Sleep(200 * time.Millisecond)
	cancel()

	select {
	case r := <-done:
		if r.err == nil {
			t.Fatal("expected prepareWorkdir to fail after ctx cancel")
		}
		if r.elapsed > 2*time.Second {
			t.Errorf("prepareWorkdir took %s after cancel; expected <2s", r.elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("prepareWorkdir did not return within 3s of ctx cancel")
	}
}

func TestScanNewFiles_OnlyDiffSinceSnapshot(t *testing.T) {
	d, _ := newTestDaemon(t)
	wsID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()
	wd, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, cardID, agentID)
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
	wd, err := d.prepareWorkdir(context.Background(), uuid.New(), uuid.New(), uuid.New(), uuid.New())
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
	wsID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(wd1, "inputs", "stale.txt")
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseWorkdirLock(wd1)

	wd2, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd2) })

	if _, err := os.Stat(filepath.Join(wd2, "inputs", "stale.txt")); !os.IsNotExist(err) {
		t.Errorf("inputs/ should be wiped per run, but stale.txt survived: %v", err)
	}
}
