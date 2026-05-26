package daemon

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// gcLoop periodically cleans up old per-(card, agent) workdirs.
//
// Current policy: LRU + retention window. Keep the 50 most-recently-used
// (card, agent) dirs unconditionally; remove the rest if their mtime is older
// than WorkdirRetention.
//
// TODO: extend to drop dirs whose (card, agent) was deleted in the server's
// DB. Requires either a server endpoint (POST /api/daemon/alive-card-agents)
// or a server→daemon notification on workspace/card/agent deletion. Tracked
// in docs/per-card-workdir-proposal.md §3.5.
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
	// Layout: <root>/<wsShort>_<cardShort>/<agentShort>/
	// Reserved top-level names start with "_" (e.g. "_projects" for the
	// per-project asset cache); skip those so the two-level scan doesn't
	// mistake them for a card directory tree.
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
				log.Printf("workdir GC: %v", err)
			}
		}
	}
	// Best-effort: prune now-empty card-level dirs left over after agent GC.
	// Same reserved-prefix rule applies — never delete _projects/ etc. even
	// if it happens to be empty at this moment.
	for _, c := range cards {
		if !c.IsDir() {
			continue
		}
		if strings.HasPrefix(c.Name(), "_") {
			continue
		}
		cardDir := filepath.Join(root, c.Name())
		entries, err := os.ReadDir(cardDir)
		if err == nil && len(entries) == 0 {
			_ = os.Remove(cardDir)
		}
	}
}
