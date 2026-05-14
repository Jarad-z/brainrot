package service

import (
	"context"
	"log"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Sweeper struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
	not  *daemonws.Notifier
	ap   *Approval

	Interval time.Duration
}

func NewSweeper(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus, not *daemonws.Notifier, ap *Approval) *Sweeper {
	return &Sweeper{pool: pool, q: q, bus: bus, not: not, ap: ap, Interval: 30 * time.Second}
}

func (s *Sweeper) Run(ctx context.Context) {
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
		}
	}
}

func (s *Sweeper) tick(ctx context.Context) {
	stale, err := s.q.MarkRuntimesStale(ctx)
	if err != nil {
		log.Printf("sweeper marking stale: %v", err)
	}
	for _, r := range stale {
		if s.bus != nil {
			s.bus.Publish(events.Event{
				Type: events.RuntimeOffline, Scope: "workspace", ID: r.WorkspaceID,
				Payload: map[string]any{"runtime_id": r.ID},
			})
		}
	}
	if runs, err := s.q.SweepStaleRuns(ctx); err == nil {
		for _, r := range runs {
			if s.bus != nil {
				s.bus.Publish(events.Event{
					Type: events.RunCompleted, Scope: "task", ID: r.TaskCardID,
					Payload: map[string]any{"run_id": r.ID, "status": "failed", "error": "runtime_offline"},
				})
			}
		}
	} else {
		log.Printf("sweeper sweep stale runs: %v", err)
	}
	if _, err := s.ap.TimeoutExpired(ctx); err != nil {
		log.Printf("sweeper approval timeouts: %v", err)
	}
}
