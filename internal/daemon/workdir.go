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

// prepareWorkdir creates (or reuses) the per-(card, agent) workdir for this run.
//
// Path: <WorkdirRoot>/<wsShort>_<cardShort>/<agentShort>/workdir
//
// The leading <wsShort>_ segment scopes the path to the originating workspace.
// A marketplace publisher's daemon can receive task cards from many workspaces;
// without the prefix, two different cards in different workspaces that happen
// to share the first 8 hex chars of their UUIDs would collide on the same
// directory. The prefix eliminates that risk entirely.
//
// Same (ws, card, agent) reuses the same directory across runs — this is required
// for Claude CLI's --resume to find its session jsonl (which is keyed by HOME +
// encoded-cwd, both of which must be stable across runs).
//
// Concurrency: same (card, agent) MUST NOT run concurrently. This is enforced
// by (1) the DB partial unique index on agent_task_queue (only one active run
// per task_card) and (2) the file lock acquired here (defense in depth).
//
// inputs/ is wiped on every run because it represents this run's project assets,
// not cumulative state.
//
// runID is not used in the path but kept in the signature for log/error context.
//
// Lock release contract: the canonical release is an explicit releaseWorkdirLock
// call in runner.handleTask just before Complete() — see the comment there for
// why ordering matters. handleTask also keeps a defer fallback that releases
// the lock if it wasn't released explicitly (panics / early returns).
//
// ctx is observed during the lock-acquisition retry loop so daemon shutdown
// doesn't block for the full retry window.
func (d *Daemon) prepareWorkdir(ctx context.Context, runID, workspaceID, taskCardID, agentID uuid.UUID) (string, error) {
	wsShort := workspaceID.String()[:8]
	cardShort := taskCardID.String()[:8]
	agentShort := agentID.String()[:8]
	wd := filepath.Join(d.Cfg.WorkdirRoot, wsShort+"_"+cardShort, agentShort, "workdir")
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return "", err
	}
	// Retry the lock briefly: the prior run on this (card, agent) may have
	// finished server-side (cancel or done) but still be unwinding its
	// handleTask on the daemon — between Complete returning to the server
	// and the lock being released, the server may already have promoted /
	// created the next run that this daemon then claims. A short retry
	// window absorbs that race; if it persists, we fail.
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
			return "", fmt.Errorf("run %s: workdir busy for (ws=%s, card=%s, agent=%s) after %s: %w",
				runID, wsShort, cardShort, agentShort, lockTimeout, lockErr)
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
// daemon's per-run agent intrinsic + plugin overlay), and the workdir lock
// file. Any other dotfile at the workdir root is also skipped as a
// catch-all for CLI cache files we don't know about.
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
	case "inputs", ".claude", ".brainrot_lock":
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
