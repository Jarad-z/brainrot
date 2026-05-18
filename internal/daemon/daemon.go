package daemon

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

type Daemon struct {
	Cfg            Config
	Client         *Client
	BackendFactory func(snap backend.Task) backend.Backend
	DeadLetter     *DeadLetter

	sem  chan struct{}
	runs sync.Map // run_id -> *Run
}

type Run struct {
	ID            uuid.UUID
	Cancel        context.CancelFunc
	mu            sync.Mutex
	approvalChans map[uuid.UUID]chan backend.ApprovalDecision
}

func New(cfg Config, factory func(backend.Task) backend.Backend) (*Daemon, error) {
	id, err := uuid.Parse(cfg.RuntimeID)
	if err != nil {
		return nil, err
	}
	home, _ := os.UserHomeDir()
	dl := NewDeadLetter(filepath.Join(home, ".brainrot", "dead-letter"))
	return &Daemon{
		Cfg:            cfg,
		Client:         NewClient(cfg.ServerURL, id, cfg.RuntimeSecret),
		BackendFactory: factory,
		DeadLetter:     dl,
		sem:            make(chan struct{}, cfg.Capacity),
	}, nil
}

func (d *Daemon) Run(ctx context.Context) error {
	log.Printf("daemon: starting (runtime=%s capacity=%d)", d.Cfg.RuntimeID, d.Cfg.Capacity)
	// Send an initial heartbeat synchronously before starting the poll loop.
	// Why: SweepStaleRuns fails any run whose runtime currently has online=false.
	// On daemon restart after the runtime was marked stale, the poll ticker can
	// fire and claim a pending run before the heartbeat ticker's first tick
	// flips online back to true — the sweeper then races the claim and flips
	// the run to failed/runtime_offline.
	cap := d.Cfg.Capacity
	reason := ""
	if !hasEnoughDiskSpace(d.Cfg.WorkdirRoot) {
		reason = "disk_full"
	}
	if err := d.Client.Heartbeat(ctx, reason == "", 0, &cap, reason); err != nil {
		log.Printf("initial heartbeat: %v", err)
	}
	go d.replayDeadLetter(ctx)
	go d.heartbeatLoop(ctx)
	go d.pollLoop(ctx)
	go d.wakeupLoop(ctx)
	go d.gcLoop(ctx)
	<-ctx.Done()
	log.Printf("daemon: shutting down")
	return nil
}

func (d *Daemon) replayDeadLetter(ctx context.Context) {
	_ = d.DeadLetter.Replay(ctx, func(ctx context.Context, runID uuid.UUID, mr protocol.MessageReport) error {
		return d.Client.ReportMessage(ctx, runID, mr)
	})
}
