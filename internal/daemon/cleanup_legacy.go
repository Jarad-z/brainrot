package daemon

import (
	"log"
	"os"
	"path/filepath"
	"strings"
)

// legacyCleanupSentinel marks that the one-time legacy-layout cleanup has run
// for this WorkdirRoot. Its presence makes cleanupLegacyLayout a no-op on
// every subsequent start, so the destructive pass executes at most once per
// daemon root.
const legacyCleanupSentinel = ".migrated-v2"

// cleanupLegacyLayout performs a ONE-TIME removal of pre-refactor workdir
// residue at daemon startup.
//
// Old layouts placed card workdirs directly under WorkdirRoot:
//   - <root>/<wsShort>_<cardShort>/<agentShort>/workdir   (per-(card,agent))
//   - <root>/<cardShort>/...                              (even older)
//
// The current layout lives entirely under reserved "_"-prefixed dirs
// (_projects/, _plugins/), so any top-level directory NOT starting with "_"
// is dead residue from a daemon that ran the old code. We remove all of them
// in one sweep, then drop a sentinel file so we never run the destructive
// pass again — that protects any directory a user might intentionally place
// at the root later from being swept by a routine restart.
//
// Hard-cutover note: this is safe because the old daemon uploaded every run's
// outputs via scanNewFiles before this version ever starts; the residue holds
// no un-uploaded state. Old claude session jsonl files live under the
// operator's ~/.claude/projects (keyed by the OLD encoded cwd) and are
// intentionally not migrated — they simply won't be found, and the first
// post-cutover run per card starts a fresh session. See encode_cwd_test.go.
func (d *Daemon) cleanupLegacyLayout() {
	root := d.Cfg.WorkdirRoot
	sentinel := filepath.Join(root, legacyCleanupSentinel)
	if _, err := os.Stat(sentinel); err == nil {
		return // already cleaned this root
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		// Root doesn't exist yet (fresh daemon) — nothing to clean, but still
		// drop the sentinel so we don't re-scan on every start.
		if os.IsNotExist(err) {
			if mkErr := os.MkdirAll(root, 0o755); mkErr == nil {
				_ = os.WriteFile(sentinel, []byte("v2\n"), 0o644)
			}
		}
		return
	}

	removed := 0
	for _, e := range entries {
		name := e.Name()
		// Preserve the current layout and the sentinel itself. Everything
		// else at the top level that is a directory not starting with "_" is
		// legacy residue.
		if !e.IsDir() || strings.HasPrefix(name, "_") {
			continue
		}
		full := filepath.Join(root, name)
		if err := os.RemoveAll(full); err != nil {
			log.Printf("legacy cleanup: remove %s: %v", full, err)
			continue
		}
		removed++
	}
	if removed > 0 {
		log.Printf("legacy cleanup: removed %d pre-refactor workdir dir(s) under %s", removed, root)
	}
	if err := os.WriteFile(sentinel, []byte("v2\n"), 0o644); err != nil {
		log.Printf("legacy cleanup: write sentinel: %v", err)
	}
}
