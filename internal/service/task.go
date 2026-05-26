package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Task struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	proj *Project
	ws   *Workspace
	bus  *events.Bus
}

func NewTask(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace, proj *Project) *Task {
	return &Task{pool: pool, q: q, ws: ws, proj: proj}
}

// WithBus enables event publishing on this service.
// Returns the receiver for fluent wiring.
func (s *Task) WithBus(bus *events.Bus) *Task { s.bus = bus; return s }

func (s *Task) Create(ctx context.Context, caller, projectID uuid.UUID, title, summary string, sortOrder float64) (dbgen.TaskCard, error) {
	p, err := s.proj.Get(ctx, caller, projectID)
	if err != nil {
		return dbgen.TaskCard{}, err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.TaskCard{}, err
	}
	row, err := s.q.CreateTaskCard(ctx, dbgen.CreateTaskCardParams{
		ProjectID: projectID, Title: title, Summary: summary, SortOrder: sortOrder, CreatedBy: caller,
	})
	if err != nil {
		return row, err
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.TaskCreated, Scope: "project", ID: row.ProjectID,
			Payload: map[string]any{"task": row},
		})
	}
	return row, nil
}

func (s *Task) List(ctx context.Context, caller, projectID uuid.UUID) ([]dbgen.ListTaskCardsByProjectRow, error) {
	if _, err := s.proj.Get(ctx, caller, projectID); err != nil {
		return nil, err
	}
	return s.q.ListTaskCardsByProject(ctx, projectID)
}

// Get returns a single task card. Caller must be a member of the project's
// workspace. Used by the brainrot CLI's `task get` command and any future
// consumer that wants a card by id without a project parameter.
func (s *Task) Get(ctx context.Context, caller, taskID uuid.UUID) (dbgen.TaskCard, error) {
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return dbgen.TaskCard{}, err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return dbgen.TaskCard{}, err
	}
	if _, err := s.ws.RoleFor(ctx, p.WorkspaceID, caller); err != nil {
		return dbgen.TaskCard{}, ErrForbidden
	}
	return row, nil
}

func (s *Task) SetStatus(ctx context.Context, caller, taskID uuid.UUID, status string) error {
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	switch status {
	case "open", "in_progress", "done", "blocked", "archived":
	default:
		return ErrInvalidArg
	}
	return s.q.UpdateTaskCardStatus(ctx, dbgen.UpdateTaskCardStatusParams{ID: taskID, Status: status})
}

// CancelActiveRun atomically cancels the in-flight run on this card (if any)
// AND clears the `queued` metadata flag from every user message on the card,
// so a future successful run does not resurrect them via promoteQueued.
// Returns the canceled run ID and runtime ID so the caller can notify the daemon.
func (s *Task) CancelActiveRun(ctx context.Context, caller, taskID uuid.UUID) (runID, runtimeID uuid.UUID, err error) {
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return uuid.Nil, uuid.Nil, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	r, err := qtx.CancelActiveRunForCard(ctx, taskID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := qtx.ClearQueuedMessagesForCard(ctx, taskID); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	return r.ID, r.RuntimeID, nil
}
