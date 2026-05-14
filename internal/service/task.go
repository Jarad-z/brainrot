package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Task struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	proj *Project
	ws   *Workspace
}

func NewTask(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace, proj *Project) *Task {
	return &Task{pool: pool, q: q, ws: ws, proj: proj}
}

func (s *Task) Create(ctx context.Context, caller, projectID uuid.UUID, title, summary string, sortOrder float64) (dbgen.TaskCard, error) {
	p, err := s.proj.Get(ctx, caller, projectID)
	if err != nil {
		return dbgen.TaskCard{}, err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.TaskCard{}, err
	}
	return s.q.CreateTaskCard(ctx, dbgen.CreateTaskCardParams{
		ProjectID: projectID, Title: title, Summary: summary, SortOrder: sortOrder, CreatedBy: caller,
	})
}

func (s *Task) List(ctx context.Context, caller, projectID uuid.UUID) ([]dbgen.ListTaskCardsByProjectRow, error) {
	if _, err := s.proj.Get(ctx, caller, projectID); err != nil {
		return nil, err
	}
	return s.q.ListTaskCardsByProject(ctx, projectID)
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
	if status != "open" && status != "done" {
		return ErrInvalidArg
	}
	return s.q.UpdateTaskCardStatus(ctx, dbgen.UpdateTaskCardStatusParams{ID: taskID, Status: status})
}

// CancelActiveRun atomically cancels the in-flight run on this card (if any).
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
	r, err := s.q.CancelActiveRunForCard(ctx, taskID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	return r.ID, r.RuntimeID, nil
}
