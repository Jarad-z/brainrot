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

// TestPrepareWorkdir_PathIsProjectCardLayout asserts the new card-level shared
// cwd: <root>/_projects/<projectID>/cards/<card8>/ . workspaceID is no longer
// part of the path because the daemon is already per-workspace; projectID +
// cardShort are sufficient and yield a far more readable tree.
//
// agentID is no longer part of the path either: all agents that ever run on
// this card share the same cwd. Cross-agent isolation comes from claude's own
// per-session_id jsonl files (verified in Step 0).
func TestPrepareWorkdir_PathIsProjectCardLayout(t *testing.T) {
	d, root := newTestDaemon(t)
	runID := uuid.New()
	wsID := uuid.New()
	projectID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd, err := d.prepareWorkdir(context.Background(), runID, wsID, projectID, cardID, agentID)
	if err != nil {
		t.Fatalf("prepareWorkdir: %v", err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd) })

	cardShort := cardID.String()[:8]
	want := filepath.Join(root, "_projects", projectID.String(), "cards", cardShort)
	if wd != want {
		t.Errorf("workdir path:\n got  %s\n want %s", wd, want)
	}
	// The path must not include workspace short or agent short — those are
	// gone from the layout. (workspaceID is still in the function signature
	// for logging / future use, but does NOT appear on disk.)
	if strings.Contains(wd, wsID.String()[:8]) {
		t.Errorf("workdir path should no longer contain wsShort, got: %s", wd)
	}
	if strings.Contains(wd, agentID.String()[:8]) {
		t.Errorf("workdir path should no longer contain agentShort, got: %s", wd)
	}
}

// TestPrepareWorkdir_ReusesAcrossRunsAndAgents asserts the same cwd is reused
// not just across runs of the same (card, agent) — but across different agents
// on the same card. Two agents on the same card write to the same outputs/
// directory; this is the central feature of the new layout.
func TestPrepareWorkdir_ReusesAcrossRunsAndAgents(t *testing.T) {
	d, _ := newTestDaemon(t)
	wsID := uuid.New()
	projectID := uuid.New()
	cardID := uuid.New()
	agentA := uuid.New()
	agentB := uuid.New()

	// Run 1: agentA writes marker
	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd1, "from-a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseWorkdirLock(wd1)

	// Run 2: agentB on the same card — must see the same cwd and agentA's file
	wd2, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd2) })

	if wd1 != wd2 {
		t.Errorf("same card, different agents must share cwd:\n  agentA: %s\n  agentB: %s", wd1, wd2)
	}
	if _, err := os.Stat(filepath.Join(wd2, "from-a.txt")); err != nil {
		t.Errorf("agentB should see agentA's output: %v", err)
	}
}

// TestPrepareWorkdir_NilProjectUsesNamedBucket asserts that a run whose
// project failed to resolve server-side (projectID == uuid.Nil) lands in a
// clearly named "_no-project" bucket rather than the all-zero UUID directory.
// This is the fallback for service.Runtime dispatching a run with an
// unresolved project (non-fatal there). The old ws-scoped layout never hit
// this because workspaceID is always populated.
func TestPrepareWorkdir_NilProjectUsesNamedBucket(t *testing.T) {
	d, root := newTestDaemon(t)
	wsID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, uuid.Nil, cardID, agentID)
	if err != nil {
		t.Fatalf("prepareWorkdir: %v", err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd) })

	cardShort := cardID.String()[:8]
	want := filepath.Join(root, "_projects", "_no-project", "cards", cardShort)
	if wd != want {
		t.Errorf("nil-project workdir path:\n got  %s\n want %s", wd, want)
	}
	if strings.Contains(wd, uuid.Nil.String()) {
		t.Errorf("nil-project path must not embed the all-zero UUID, got: %s", wd)
	}
}

// TestPrepareWorkdir_InputsAlwaysFresh confirms inputs/ is wiped per run
// regardless of which agent is running. Same semantics as before — inputs/
// represents "this run's project assets", not cumulative state.
func TestPrepareWorkdir_InputsAlwaysFresh(t *testing.T) {
	d, _ := newTestDaemon(t)
	wsID := uuid.New()
	projectID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(wd1, "inputs", "stale.txt")
	if err := os.WriteFile(stale, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseWorkdirLock(wd1)

	wd2, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd2) })

	if _, err := os.Stat(filepath.Join(wd2, "inputs", "stale.txt")); !os.IsNotExist(err) {
		t.Errorf("inputs/ should be wiped per run, but stale.txt survived: %v", err)
	}
}

// TestPrepareWorkdir_OutputsIsPersistent asserts files in cwd root (and
// outputs/) survive across runs. Inverse of the inputs/-wiped test.
func TestPrepareWorkdir_OutputsIsPersistent(t *testing.T) {
	d, _ := newTestDaemon(t)
	wsID := uuid.New()
	projectID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd1, "result.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(wd1, "outputs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd1, "outputs", "final.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	releaseWorkdirLock(wd1)

	wd2, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { releaseWorkdirLock(wd2) })

	for _, p := range []string{"result.txt", filepath.Join("outputs", "final.mp4")} {
		if _, err := os.Stat(filepath.Join(wd2, p)); err != nil {
			t.Errorf("%s should persist across runs: %v", p, err)
		}
	}
}

// TestPrepareWorkdir_LockBlocksConcurrent — the existing card-level
// concurrency guarantee from the DB partial unique index is still backed
// by a workdir-level lock as defense in depth.
func TestPrepareWorkdir_LockBlocksConcurrent(t *testing.T) {
	d, _ := newTestDaemon(t)
	wsID := uuid.New()
	projectID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}

	type result struct {
		wd  string
		err error
	}
	done := make(chan result, 1)
	started := make(chan struct{})
	var startOnce sync.Once
	go func() {
		startOnce.Do(func() { close(started) })
		wd2, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentID)
		done <- result{wd: wd2, err: err}
	}()

	<-started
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
	projectID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()

	wd1, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentID)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWorkdirLock(wd1)

	ctx, cancel := context.WithCancel(context.Background())

	type result struct {
		err     error
		elapsed time.Duration
	}
	done := make(chan result, 1)
	go func() {
		t0 := time.Now()
		_, err := d.prepareWorkdir(ctx, uuid.New(), wsID, projectID, cardID, agentID)
		done <- result{err: err, elapsed: time.Since(t0)}
	}()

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
	projectID := uuid.New()
	cardID := uuid.New()
	agentID := uuid.New()
	wd, err := d.prepareWorkdir(context.Background(), uuid.New(), wsID, projectID, cardID, agentID)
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

// TestScanNewFiles_SkipsProjectClaudeMD asserts the daemon-written CLAUDE.md
// at the workdir root is NOT uploaded as an agent artifact. CLAUDE.md is not a
// dotfile, so the generic root-dotfile skip does not cover it — it needs an
// explicit exclusion, or every run would upload the daemon's own conventions
// file as if the agent produced it.
func TestScanNewFiles_SkipsProjectClaudeMD(t *testing.T) {
	d, _ := newTestDaemon(t)
	wd, err := d.prepareWorkdir(context.Background(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWorkdirLock(wd)

	before, _ := snapshotWorkdir(wd)

	if err := os.WriteFile(filepath.Join(wd, "CLAUDE.md"), []byte("# conventions"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wd, "real_output.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	files, err := d.scanNewFiles(wd, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range files {
		if filepath.Base(p) == "CLAUDE.md" {
			t.Errorf("scanNewFiles must skip the daemon-written CLAUDE.md, but it was included")
		}
	}
	// Sanity: a genuine output is still picked up.
	hasReal := false
	for _, p := range files {
		if filepath.Base(p) == "real_output.txt" {
			hasReal = true
		}
	}
	if !hasReal {
		t.Error("real_output.txt should be in scan output")
	}
}

func TestScanNewFiles_SkipsClaudeDirAndDotFiles(t *testing.T) {
	d, _ := newTestDaemon(t)
	wd, err := d.prepareWorkdir(context.Background(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseWorkdirLock(wd)

	before, _ := snapshotWorkdir(wd)

	must := []string{
		filepath.Join(wd, ".claude", "skills", "trust-probe", "SKILL.md"),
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

// TestGC_RemovesOldInactiveCardCwd asserts the new-layout GC reclaims a card
// cwd under _projects/<pid>/cards/<card8>/ when it is past the retention window
// AND not in the most-recently-used keep set. This is the replacement for the
// legacy two-level GC, adapted to the card-level shared cwd layout.
func TestGC_RemovesOldInactiveCardCwd(t *testing.T) {
	d, root := newTestDaemon(t)
	d.Cfg.WorkdirRetention = time.Hour
	projectID := uuid.New().String()

	oldTime := time.Now().Add(-72 * time.Hour)
	// 60 old card cwds, none active, all past cutoff. GC keeps the 50 newest
	// unconditionally, so ~10 of these should be removed.
	for i := 0; i < 60; i++ {
		cardWd := filepath.Join(root, "_projects", projectID, "cards", uuid.New().String()[:8])
		if err := os.MkdirAll(cardWd, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(cardWd, oldTime, oldTime)
	}

	d.gcOnce()

	cardsDir := filepath.Join(root, "_projects", projectID, "cards")
	remaining, _ := os.ReadDir(cardsDir)
	if len(remaining) >= 60 {
		t.Errorf("expected GC to reclaim some old card cwds, still have %d", len(remaining))
	}
	if len(remaining) < 50 {
		t.Errorf("GC removed too many: %d remaining (should keep at least 50 newest)", len(remaining))
	}
}

// TestGC_NeverRemovesActiveCardCwd asserts an active card's cwd is NEVER
// reclaimed, even if its mtime is ancient — an agent process may be writing it.
func TestGC_NeverRemovesActiveCardCwd(t *testing.T) {
	d, root := newTestDaemon(t)
	d.Cfg.WorkdirRetention = time.Hour
	projectID := uuid.New().String()

	activeCardID := uuid.New()
	activeWd := filepath.Join(root, "_projects", projectID, "cards", activeCardID.String()[:8])
	if err := os.MkdirAll(activeWd, 0o755); err != nil {
		t.Fatal(err)
	}
	ancient := time.Now().Add(-9999 * time.Hour)
	_ = os.Chtimes(activeWd, ancient, ancient)
	d.activeCards.Store(activeCardID, struct{}{})

	// Pad with enough old inactive cwds to push the active one out of the
	// top-50 LRU keep set, so only the active guard can save it.
	for i := 0; i < 60; i++ {
		cardWd := filepath.Join(root, "_projects", projectID, "cards", uuid.New().String()[:8])
		if err := os.MkdirAll(cardWd, 0o755); err != nil {
			t.Fatal(err)
		}
		recent := time.Now().Add(-2 * time.Hour)
		_ = os.Chtimes(cardWd, recent, recent)
	}

	d.gcOnce()

	if _, err := os.Stat(activeWd); err != nil {
		t.Errorf("active card cwd must never be GC'd, but it was removed: %v", err)
	}
}

// TestGC_KeepsRecentCardCwd asserts a recently-used card cwd (within retention)
// survives even when not active.
func TestGC_KeepsRecentCardCwd(t *testing.T) {
	d, root := newTestDaemon(t)
	d.Cfg.WorkdirRetention = time.Hour
	projectID := uuid.New().String()

	recentWd := filepath.Join(root, "_projects", projectID, "cards", uuid.New().String()[:8])
	if err := os.MkdirAll(recentWd, 0o755); err != nil {
		t.Fatal(err)
	}
	// mtime is "now" → within retention → must survive.

	d.gcOnce()

	if _, err := os.Stat(recentWd); err != nil {
		t.Errorf("recent card cwd was unexpectedly removed: %v", err)
	}
}

// TestGC_NeverTouchesAssetsOrArtifactsPools asserts GC reclaims only card cwds,
// never the per-project assets/ or artifacts/ cache pools that live as siblings
// of cards/ under _projects/<pid>/.
func TestGC_NeverTouchesAssetsOrArtifactsPools(t *testing.T) {
	d, root := newTestDaemon(t)
	d.Cfg.WorkdirRetention = time.Hour
	projectID := uuid.New().String()

	assetsDir := filepath.Join(root, "_projects", projectID, "assets")
	artifactsDir := filepath.Join(root, "_projects", projectID, "artifacts", "somecard")
	for _, dir := range []string{assetsDir, artifactsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		ancient := time.Now().Add(-9999 * time.Hour)
		_ = os.Chtimes(dir, ancient, ancient)
	}

	d.gcOnce()

	for _, dir := range []string{assetsDir, artifactsDir} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("GC must not touch the pool dir %s: %v", dir, err)
		}
	}
}
