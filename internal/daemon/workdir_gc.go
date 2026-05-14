package daemon

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"
)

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
	for _, c := range cards {
		if !c.IsDir() {
			continue
		}
		runs, err := os.ReadDir(filepath.Join(root, c.Name()))
		if err != nil {
			continue
		}
		for _, r := range runs {
			if !r.IsDir() {
				continue
			}
			full := filepath.Join(root, c.Name(), r.Name())
			info, err := r.Info()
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
}
