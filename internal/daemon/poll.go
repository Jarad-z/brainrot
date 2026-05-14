package daemon

import (
	"context"
	"log"
	"time"
)

func (d *Daemon) pollLoop(ctx context.Context) {
	t := time.NewTicker(d.Cfg.PollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.tryClaim(ctx)
		}
	}
}

func (d *Daemon) tryClaim(ctx context.Context) {
	if !hasEnoughDiskSpace(d.Cfg.WorkdirRoot) {
		return
	}
	select {
	case d.sem <- struct{}{}:
	default:
		return
	}
	tasks, err := d.Client.Claim(ctx, 1)
	if err != nil || len(tasks) == 0 {
		<-d.sem
		if err != nil {
			log.Printf("claim: %v", err)
		}
		return
	}
	task := tasks[0]
	go func() {
		defer func() { <-d.sem }()
		d.handleTask(ctx, task)
	}()
	d.tryClaim(ctx)
}
