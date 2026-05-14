package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Project struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	ws   *Workspace
}

func NewProject(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace) *Project {
	return &Project{pool: pool, q: q, ws: ws}
}

func (s *Project) Create(ctx context.Context, caller, wsID uuid.UUID, name, desc string) (dbgen.Project, error) {
	if err := s.ws.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Project{}, err
	}
	return s.q.CreateProject(ctx, dbgen.CreateProjectParams{
		WorkspaceID: wsID, Name: name, Description: desc, CreatedBy: caller,
	})
}

func (s *Project) Get(ctx context.Context, caller, projectID uuid.UUID) (dbgen.Project, error) {
	row, err := s.q.GetProject(ctx, projectID)
	if err != nil {
		return dbgen.Project{}, err
	}
	if err := s.ws.requireRole(ctx, row.WorkspaceID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return dbgen.Project{}, err
	}
	return row, nil
}

func (s *Project) List(ctx context.Context, caller, wsID uuid.UUID) ([]dbgen.Project, error) {
	if err := s.ws.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	return s.q.ListProjectsByWorkspace(ctx, wsID)
}

func (s *Project) Archive(ctx context.Context, caller, projectID uuid.UUID) error {
	p, err := s.q.GetProject(ctx, projectID)
	if err != nil {
		return err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	return s.q.ArchiveProject(ctx, projectID)
}
