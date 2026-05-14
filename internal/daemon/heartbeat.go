package daemon

import (
	"context"
	"log"
	"time"
)

func (d *Daemon) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(d.Cfg.HeartbeatInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			cap := d.Cfg.Capacity
			if err := d.Client.Heartbeat(ctx, true, d.activeCount(), &cap, ""); err != nil {
				log.Printf("heartbeat: %v", err)
			}
		}
	}
}

func (d *Daemon) activeCount() int {
	n := 0
	d.runs.Range(func(_, _ any) bool { n++; return true })
	return n
}
