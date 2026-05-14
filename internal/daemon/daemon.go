package daemon

import (
	"context"
	"log"
	"sync"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

type Daemon struct {
	Cfg            Config
	Client         *Client
	BackendFactory func(snap backend.Task) backend.Backend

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
	return &Daemon{
		Cfg:            cfg,
		Client:         NewClient(cfg.ServerURL, id, cfg.RuntimeSecret),
		BackendFactory: factory,
		sem:            make(chan struct{}, cfg.Capacity),
	}, nil
}

func (d *Daemon) Run(ctx context.Context) error {
	log.Printf("daemon: starting (runtime=%s capacity=%d)", d.Cfg.RuntimeID, d.Cfg.Capacity)
	go d.heartbeatLoop(ctx)
	go d.pollLoop(ctx)
	go d.wakeupLoop(ctx)
	<-ctx.Done()
	log.Printf("daemon: shutting down")
	return nil
}
