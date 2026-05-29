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
	// activeCards is the set of task_card IDs this daemon is CURRENTLY running
	// (an agent process is actively writing the card's cwd). Keyed by
	// uuid.UUID, value struct{}. handleTask Stores on entry and Deletes on
	// exit. reconcileProjectArtifacts consults it to decide whether a pooled
	// card dir is a live working copy whose just-produced (not-yet-uploaded)
	// files must NOT be pruned. It is deliberately a runtime set, not a disk
	// trace: a card can drift between daemons, and a disk heuristic would
	// wrongly pin a drifted card as "mine forever" and never re-align it to a
	// newer version produced elsewhere. See reconcileProjectArtifacts.
	activeCards sync.Map // uuid.UUID -> struct{}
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
	// One-time removal of pre-refactor workdir residue (no-op after the first
	// run per root, guarded by a sentinel). Done synchronously before the GC
	// loop so a single startup leaves the tree in the current layout only.
	d.cleanupLegacyLayout()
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
