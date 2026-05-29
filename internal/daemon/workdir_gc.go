package daemon

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// gcLoop periodically cleans up old per-card cwds.
//
// Policy: LRU + retention window. Keep the 50 most-recently-used card cwds
// unconditionally; remove the rest if their mtime is older than
// WorkdirRetention. A card currently running on this daemon (in
// d.activeCards) is NEVER removed regardless of age — an agent process may be
// actively writing it.
//
// The card cwd is the agent's persistent working tree (it is also the
// authoritative copy of the card's outputs until uploaded), so reclaiming it
// is a cache-eviction decision, not a correctness one: anything uploaded lives
// on the server and re-downloads into the artifacts pool on demand. The
// retention window therefore exists only to bound disk growth.
//
// TODO: extend to drop cwds whose card was deleted in the server's DB.
// Requires either a server endpoint (POST /api/daemon/alive-cards) or a
// server→daemon notification on card deletion. Until then a deleted card's
// cwd ages out via the retention window. Tracked in
// docs/per-card-workdir-proposal.md §3.5.
func (d *Daemon) gcLoop(ctx context.Context) {
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	d.gcOnce()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.gcOnce()
		}
	}
}

func (d *Daemon) gcOnce() {
	d.gcCardCwds()
	d.gcLegacyLayout()
}

// gcCardCwds reclaims old, inactive card cwds in the current layout:
//
//	<root>/_projects/<projectID>/cards/<cardShort>/
//
// It walks every project's cards/ directory, collects candidate cwds, keeps
// the 50 most-recently-used unconditionally, and removes the rest if past the
// retention cutoff — except cwds whose card is currently active on this
// daemon, which are never removed.
func (d *Daemon) gcCardCwds() {
	root := d.Cfg.WorkdirRoot
	projectsRoot := filepath.Join(root, "_projects")
	projects, err := os.ReadDir(projectsRoot)
	if err != nil {
		return // no _projects/ yet (fresh daemon) — nothing to GC
	}

	// activePrefixes: the <card8> prefixes of cards running right now. A cwd
	// dir name starting with one of these is protected. Prefix match (not
	// exact UUID) because the on-disk dir name is the 8-char card short, and
	// a collision only ever OVER-protects (skips one eviction), never deletes
	// a live working copy.
	activePrefixes := map[string]struct{}{}
	d.activeCards.Range(func(k, _ any) bool {
		if id, ok := k.(uuid.UUID); ok {
			activePrefixes[id.String()[:8]] = struct{}{}
		}
		return true
	})

	type entry struct {
		path string
		mod  time.Time
	}
	var all []entry
	for _, p := range projects {
		if !p.IsDir() {
			continue
		}
		cardsDir := filepath.Join(projectsRoot, p.Name(), "cards")
		cards, err := os.ReadDir(cardsDir)
		if err != nil {
			continue // project has no cards/ (assets-only, etc.)
		}
		for _, c := range cards {
			if !c.IsDir() {
				continue
			}
			name := c.Name()
			// Never a candidate if the card is active right now.
			if len(name) >= 8 {
				if _, active := activePrefixes[name[:8]]; active {
					continue
				}
			}
			info, err := c.Info()
			if err != nil {
				continue
			}
			all = append(all, entry{path: filepath.Join(cardsDir, name), mod: info.ModTime()})
		}
	}

	sort.Slice(all, func(i, j int) bool { return all[i].mod.After(all[j].mod) })
	cutoff := time.Now().Add(-d.Cfg.WorkdirRetention)
	for i, e := range all {
		if i < 50 {
			continue // keep the 50 newest unconditionally
		}
		if e.mod.Before(cutoff) {
			if err := os.RemoveAll(e.path); err != nil {
				log.Printf("workdir GC: %v", err)
			}
		}
	}
}

// gcLegacyLayout reclaims directories left over from the OLD pre-refactor
// layout: <root>/<wsShort>_<cardShort>/<agentShort>/ . These are no longer
// produced (prepareWorkdir now writes _projects/<pid>/cards/<card8>/), so this
// is purely a cleanup of historical residue from daemons that ran the old
// code. Reserved top-level names starting with "_" (e.g. "_projects") are the
// CURRENT layout and are skipped here. Same LRU+retention policy as the main
// path. This can be deleted once all daemons have run the migration cleanup
// (see Step 7 / cleanupLegacyLayout) at least once.
func (d *Daemon) gcLegacyLayout() {
	root := d.Cfg.WorkdirRoot
	cards, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type entry struct {
		path string
		mod  time.Time
	}
	var all []entry
	for _, c := range cards {
		if !c.IsDir() {
			continue
		}
		if strings.HasPrefix(c.Name(), "_") {
			continue
		}
		agents, err := os.ReadDir(filepath.Join(root, c.Name()))
		if err != nil {
			continue
		}
		for _, a := range agents {
			if !a.IsDir() {
				continue
			}
			full := filepath.Join(root, c.Name(), a.Name())
			info, err := a.Info()
			if err != nil {
				continue
			}
			all = append(all, entry{path: full, mod: info.ModTime()})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].mod.After(all[j].mod) })
	cutoff := time.Now().Add(-d.Cfg.WorkdirRetention)
	for i, e := range all {
		if i < 50 {
			continue
		}
		if e.mod.Before(cutoff) {
			if err := os.RemoveAll(e.path); err != nil {
				log.Printf("workdir GC (legacy): %v", err)
			}
		}
	}
	// Best-effort: prune now-empty legacy card-level dirs.
	for _, c := range cards {
		if !c.IsDir() || strings.HasPrefix(c.Name(), "_") {
			continue
		}
		cardDir := filepath.Join(root, c.Name())
		entries, err := os.ReadDir(cardDir)
		if err == nil && len(entries) == 0 {
			_ = os.Remove(cardDir)
		}
	}
}
