package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// prepareWorkdir creates (or reuses) the per-(card, agent) workdir for this run.
//
// Path: <WorkdirRoot>/<cardShort>/<agentShort>/workdir
//
// Same (card, agent) reuses the same directory across runs — this is required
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
// Caller MUST releaseWorkdirLock(wd) when the run completes (typically a defer
// in runner.handleTask).
func (d *Daemon) prepareWorkdir(runID, taskCardID, agentID uuid.UUID) (string, error) {
	cardShort := taskCardID.String()[:8]
	agentShort := agentID.String()[:8]
	wd := filepath.Join(d.Cfg.WorkdirRoot, cardShort, agentShort, "workdir")
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return "", err
	}
	if err := acquireWorkdirLock(wd); err != nil {
		return "", fmt.Errorf("run %s: workdir busy for (card=%s, agent=%s): %w",
			runID, cardShort, agentShort, err)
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

// scanNewFiles returns all regular files in workdir except those under inputs/.
//
// NOTE: Task 4 replaces this with scanNewFiles(workdir, before) using snapshot
// diff + artifact whitelist. Keeping the original signature here so this commit
// compiles standalone.
func (d *Daemon) scanNewFiles(workdir string) ([]string, error) {
	var out []string
	err := filepath.Walk(workdir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(workdir, path)
		if strings.HasPrefix(rel, "inputs"+string(os.PathSeparator)) || rel == "inputs" {
			return nil
		}
		if info.Mode().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	return out, err
}
