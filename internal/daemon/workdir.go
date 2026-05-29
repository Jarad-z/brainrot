package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// prepareWorkdir creates (or reuses) the per-card workdir for this run.
//
// Path: <WorkdirRoot>/_projects/<projectID>/cards/<cardShort>
//
// The path is scoped by projectID rather than workspaceID because the daemon
// is itself per-workspace (one daemon process per workspace, spawned by the
// desktop shell). projectID + cardShort then uniquely identify the directory
// within this daemon's workdir root. The leading _projects/ keeps the
// directory inside the reserved-prefix area so legacy GC (workdir_gc.go)
// does not descend into it.
//
// Same card reuses the same directory across runs AND across agents — this
// is the central feature of the new layout: every agent that ever runs on
// this card shares the same cwd, so an agent can see the outputs produced
// by sibling agents on the same card simply by listing its own cwd. Claude's
// --resume isolation across agents is provided by claude itself: distinct
// --session-id values land in distinct <UUID>.jsonl files under the same
// encoded-cwd directory (verified empirically with claude 2.1.156).
//
// Concurrency: same card MUST NOT run concurrently. This is enforced
// by (1) the DB partial unique index on agent_task_queue (only one active run
// per task_card) and (2) the card-level file lock acquired here (defense in
// depth). Since the lock is card-level not (card, agent)-level, two agents
// on the same card also serialize against each other — which matches the DB
// guarantee.
//
// inputs/ is wiped on every run because it represents this run's project
// assets, not cumulative state. Anything else under the card directory
// (outputs/, files written directly to cwd, etc.) survives across runs and
// is visible to every subsequent agent on this card.
//
// runID and workspaceID are not used in the path but kept in the signature
// for log/error context.
//
// agentID is not used in the path either; it is accepted so the call site
// (runner.handleTask) doesn't need to drop it, and so future per-agent
// telemetry can attach it to log lines without further plumbing.
//
// Lock release contract: the canonical release is an explicit releaseWorkdirLock
// call in runner.handleTask just before Complete() — see the comment there for
// why ordering matters. handleTask also keeps a defer fallback that releases
// the lock if it wasn't released explicitly (panics / early returns).
//
// ctx is observed during the lock-acquisition retry loop so daemon shutdown
// doesn't block for the full retry window.
func (d *Daemon) prepareWorkdir(ctx context.Context, runID, workspaceID, projectID, taskCardID, agentID uuid.UUID) (string, error) {
	cardShort := taskCardID.String()[:8]
	// projectID can be uuid.Nil when the server failed to resolve the card's
	// project at claim time (service.Runtime leaves it Nil and dispatches the
	// run anyway — see runtime.go, "failures here are non-fatal"). The OLD
	// layout keyed on workspaceID (always populated) so it never hit this;
	// project scoping does. Route nil-project runs into a clearly named
	// "_no-project" bucket rather than the all-zero UUID directory, so the
	// degenerate case is recognizable on disk and never collides with a real
	// project. cardShort still disambiguates cards within the bucket, and the
	// reconciles early-return on nil projectID, so there is no data mixing.
	projectSeg := projectID.String()
	if projectID == uuid.Nil {
		projectSeg = "_no-project"
	}
	wd := filepath.Join(d.Cfg.WorkdirRoot, "_projects", projectSeg, "cards", cardShort)
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return "", err
	}
	// Retry the lock briefly: the prior run on this card may have finished
	// server-side (cancel or done) but still be unwinding its handleTask on
	// the daemon — between Complete returning to the server and the lock
	// being released, the server may already have promoted / created the
	// next run that this daemon then claims. A short retry window absorbs
	// that race; if it persists, we fail.
	const (
		lockTimeout = 10 * time.Second
		lockBackoff = 100 * time.Millisecond
	)
	deadline := time.Now().Add(lockTimeout)
	var lockErr error
	for {
		lockErr = acquireWorkdirLock(wd)
		if lockErr == nil {
			break
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("run %s: workdir busy for (project=%s, card=%s) after %s: %w",
				runID, projectID, cardShort, lockTimeout, lockErr)
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("run %s: workdir lock wait interrupted: %w", runID, ctx.Err())
		case <-time.After(lockBackoff):
		}
	}
	inputs := filepath.Join(wd, "inputs")
	if err := os.RemoveAll(inputs); err != nil {
		releaseWorkdirLock(wd)
		return "", fmt.Errorf("run %s: wipe inputs: %w", runID, err)
	}
	if err := os.MkdirAll(inputs, 0o755); err != nil {
		releaseWorkdirLock(wd)
		return "", err
	}
	return wd, nil
}

// fileFingerprint identifies a file by mtime + size at snapshot time.
type fileFingerprint struct {
	Mtime time.Time
	Size  int64
}

// WorkdirSnapshot is the set of files present in the workdir at a point in time.
type WorkdirSnapshot map[string]fileFingerprint

// snapshotWorkdir records mtime+size of every regular file under workdir
// (subject to the artifact whitelist — see shouldSkipForArtifacts). Used as
// the "before" baseline so scanNewFiles can compute what THIS run produced
// or modified.
func snapshotWorkdir(workdir string) (WorkdirSnapshot, error) {
	snap := WorkdirSnapshot{}
	err := filepath.Walk(workdir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if shouldSkipForArtifacts(workdir, path, info) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if info.Mode().IsRegular() {
			snap[path] = fileFingerprint{Mtime: info.ModTime(), Size: info.Size()}
		}
		return nil
	})
	return snap, err
}

// scanNewFiles returns files created or modified since `before`. Only files
// passing the artifact whitelist (see shouldSkipForArtifacts) are considered.
//
// `before` is the WorkdirSnapshot captured immediately after prepareWorkdir,
// so per-(card, agent) workdirs that retain files from previous runs do not
// re-upload them.
func (d *Daemon) scanNewFiles(workdir string, before WorkdirSnapshot) ([]string, error) {
	var out []string
	err := filepath.Walk(workdir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if shouldSkipForArtifacts(workdir, path, info) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		prev, ok := before[path]
		if !ok {
			out = append(out, path)
			return nil
		}
		// Detect any change: NOT-equal mtime catches both forward and backward
		// edits (some FS/tools rewind mtime), and size change catches in-place
		// writes that happen to land in the same mtime tick (NTFS resolution
		// is fine but a fast write can still hit prev.Mtime exactly).
		if !info.ModTime().Equal(prev.Mtime) || info.Size() != prev.Size {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}

// shouldSkipForArtifacts returns true for paths that are NOT user-produced
// artifacts: per-run scratch (inputs/), Claude CLI staging (.claude/, the
// daemon's per-run agent intrinsic + plugin overlay), the workdir lock file,
// the daemon's per-task context dir (.agent_context/), and the daemon-written
// project conventions file (CLAUDE.md at the workdir root). Any other dotfile
// at the workdir root is also skipped as a catch-all for CLI cache files we
// don't know about.
//
// CLAUDE.md and .agent_context/ are written by the daemon itself (not the
// agent), so uploading them as artifacts would mis-attribute the daemon's own
// scaffolding as the card's output and pollute the cross-card artifact pool.
// CLAUDE.md in particular is NOT a dotfile, so the generic root-dotfile rule
// below does not cover it — it must be named explicitly.
//
// Skipping happens at the directory level too — returning true for a directory
// makes filepath.Walk skip its entire subtree (the caller checks
// info.IsDir() and returns filepath.SkipDir).
func shouldSkipForArtifacts(workdir, path string, info os.FileInfo) bool {
	rel, err := filepath.Rel(workdir, path)
	if err != nil {
		return true
	}
	if rel == "." {
		return false
	}
	parts := strings.Split(rel, string(os.PathSeparator))
	top := parts[0]
	switch top {
	case "inputs", ".claude", ".agent_context", ".brainrot_lock":
		return true
	}
	// The daemon-written project conventions file at the workdir root is not
	// an agent artifact. Only skip it at the root — a "CLAUDE.md" the agent
	// genuinely authors inside a subdirectory (e.g. docs/CLAUDE.md) is a real
	// output and must still be uploaded.
	if len(parts) == 1 && top == "CLAUDE.md" {
		return true
	}
	// Defense in depth: skip any dotfile at the workdir root that we haven't
	// explicitly enumerated (Claude CLI may drop cache files we don't know
	// about). Subdirectories like "outputs/.keep" are unaffected.
	if len(parts) == 1 && strings.HasPrefix(top, ".") {
		return true
	}
	return false
}
