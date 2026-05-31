package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/assets"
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

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.Project{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	proj, err := qtx.CreateProject(ctx, dbgen.CreateProjectParams{
		WorkspaceID: wsID, Name: name, Description: desc, CreatedBy: caller,
	})
	if err != nil {
		return dbgen.Project{}, err
	}

	jeff, err := qtx.CreateAgent(ctx, dbgen.CreateAgentParams{
		WorkspaceID:  wsID,
		RuntimeID:    nil,
		Handle:       "jeff-" + proj.ID.String()[:8],
		Name:         "Jeff",
		AvatarUrl:    pgtype.Text{},
		Description:  "Built-in project manager (coordinates cross-card work).",
		Instructions: assets.JeffInstructions(),
		Model:        pgtype.Text{},
		CustomEnv:    []byte("{}"),
		CustomArgs:   []byte("[]"),
		McpConfig:    []byte("{}"),
		Skills:       []byte("[]"),
		PluginName:   pgtype.Text{},
		Commands:     []byte("[]"),
		Subagents:    []byte("[]"),
		Hooks:        []byte("{}"),
	})
	if err != nil {
		return dbgen.Project{}, err
	}

	main, err := qtx.CreateMainCard(ctx, dbgen.CreateMainCardParams{
		ProjectID: proj.ID,
		Title:     name + " · 总管",
		Summary:   "Jeff 协调本 project 跨卡工作的主卡。",
		SortOrder: 0,
		CreatedBy: caller,
	})
	if err != nil {
		return dbgen.Project{}, err
	}

	if _, err := qtx.SetMainCardManager(ctx, dbgen.SetMainCardManagerParams{
		ID: main.ID, ManagerAgentID: &jeff.ID,
	}); err != nil {
		return dbgen.Project{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return dbgen.Project{}, err
	}
	return proj, nil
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
