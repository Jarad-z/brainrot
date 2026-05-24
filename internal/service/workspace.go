package service

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrForbidden     = errors.New("rbac: forbidden")
	ErrNotMember     = errors.New("rbac: not a member of this workspace")
	ErrInvalidArg    = errors.New("invalid argument")
	ErrUserNotFound  = errors.New("user: not found")
	ErrAlreadyMember        = errors.New("user is already a member of this workspace")
	ErrLastOwner            = errors.New("workspace: cannot leave as last owner")
	ErrInviteeBlockedInviter = errors.New("invitation: invitee has blocked inviter")
	ErrInviteeAlreadyMember  = errors.New("invitation: invitee is already a member")
	ErrInvitationNotFound    = errors.New("invitation: not found")
)

const (
	RoleOwner  = "owner"
	RoleEditor = "editor"
	RoleViewer = "viewer"
)

type Workspace struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
}

func NewWorkspace(pool *pgxpool.Pool, q *dbgen.Queries) *Workspace {
	return &Workspace{pool: pool, q: q}
}

// Create inserts a workspace and adds creator as owner. Atomic.
func (s *Workspace) Create(ctx context.Context, creator uuid.UUID, name, slug string) (dbgen.Workspace, error) {
	if name == "" || slug == "" {
		return dbgen.Workspace{}, ErrInvalidArg
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.Workspace{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	w, err := qtx.CreateWorkspace(ctx, dbgen.CreateWorkspaceParams{
		Name: name, Slug: slug, OwnerID: creator,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbgen.Workspace{}, errors.New("workspace slug already taken")
		}
		return dbgen.Workspace{}, err
	}
	if err := qtx.AddMember(ctx, dbgen.AddMemberParams{
		WorkspaceID: w.ID, UserID: creator, Role: RoleOwner,
	}); err != nil {
		return dbgen.Workspace{}, err
	}
	return w, tx.Commit(ctx)
}

// RoleFor returns the role of userID in wsID, or ErrNotMember.
func (s *Workspace) RoleFor(ctx context.Context, wsID, userID uuid.UUID) (string, error) {
	role, err := s.q.GetMemberRole(ctx, dbgen.GetMemberRoleParams{
		WorkspaceID: wsID, UserID: userID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrNotMember
		}
		return "", err
	}
	return role, nil
}

// requireRole returns ErrForbidden unless caller has any of allowed roles.
func (s *Workspace) requireRole(ctx context.Context, wsID, caller uuid.UUID, allowed ...string) error {
	r, err := s.RoleFor(ctx, wsID, caller)
	if err != nil {
		return ErrForbidden
	}
	for _, a := range allowed {
		if r == a {
			return nil
		}
	}
	return ErrForbidden
}

func (s *Workspace) AddMember(ctx context.Context, wsID, caller, target uuid.UUID, role string) error {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return err
	}
	if role != RoleOwner && role != RoleEditor && role != RoleViewer {
		return ErrInvalidArg
	}
	err := s.q.AddMember(ctx, dbgen.AddMemberParams{
		WorkspaceID: wsID, UserID: target, Role: role,
	})
	if err != nil && isUniqueViolation(err) {
		return ErrAlreadyMember
	}
	return err
}

func (s *Workspace) UpdateMemberRole(ctx context.Context, wsID, target, caller uuid.UUID, newRole string) error {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return err
	}
	return s.q.UpdateMemberRole(ctx, dbgen.UpdateMemberRoleParams{
		WorkspaceID: wsID, UserID: target, Role: newRole,
	})
}

func (s *Workspace) RemoveMember(ctx context.Context, wsID, target, caller uuid.UUID) error {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return err
	}
	return s.q.DeleteMember(ctx, dbgen.DeleteMemberParams{
		WorkspaceID: wsID, UserID: target,
	})
}

// InviteByEmail looks up a user by email and adds them as a member with role.
// v1 has no separate invitation/pending state — if the email maps to no user,
// caller gets ErrUserNotFound and must ask the user to register first.
// Owner-only.
func (s *Workspace) InviteByEmail(ctx context.Context, wsID, caller uuid.UUID, email, role string) error {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return err
	}
	if role != RoleOwner && role != RoleEditor && role != RoleViewer {
		return ErrInvalidArg
	}
	u, err := s.q.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrUserNotFound
		}
		return err
	}
	err = s.q.AddMember(ctx, dbgen.AddMemberParams{
		WorkspaceID: wsID, UserID: u.ID, Role: role,
	})
	if err != nil && isUniqueViolation(err) {
		return ErrAlreadyMember
	}
	return err
}

// ListMembers returns all members of wsID (with email/name/avatar). Member-only.
func (s *Workspace) ListMembers(ctx context.Context, wsID, caller uuid.UUID) ([]dbgen.ListMembersRow, error) {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	return s.q.ListMembers(ctx, wsID)
}

// ListForUser returns all workspaces the given user is a member of.
func (s *Workspace) ListForUser(ctx context.Context, userID uuid.UUID) ([]dbgen.Workspace, error) {
	return s.q.ListWorkspacesForUser(ctx, userID)
}

// Get returns a single workspace if the caller is a member; ErrForbidden otherwise.
func (s *Workspace) Get(ctx context.Context, wsID, caller uuid.UUID) (dbgen.Workspace, error) {
	row, err := s.q.GetWorkspaceWithRole(ctx, dbgen.GetWorkspaceWithRoleParams{
		ID: wsID, UserID: caller,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Workspace{}, ErrForbidden
		}
		return dbgen.Workspace{}, err
	}
	return dbgen.Workspace{
		ID: row.ID, Name: row.Name, Slug: row.Slug,
		OwnerID: row.OwnerID, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
	}, nil
}

// Update mutates name and/or slug. Owner-only. Passing nil for a field leaves
// it unchanged. Returns the updated row.
func (s *Workspace) Update(ctx context.Context, wsID, caller uuid.UUID, name, slug *string) (dbgen.Workspace, error) {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner); err != nil {
		return dbgen.Workspace{}, err
	}
	var nameArg, slugArg pgtype.Text
	if name != nil {
		nameArg = pgtype.Text{String: *name, Valid: true}
	}
	if slug != nil {
		slugArg = pgtype.Text{String: *slug, Valid: true}
	}
	row, err := s.q.UpdateWorkspace(ctx, dbgen.UpdateWorkspaceParams{
		ID:   wsID,
		Name: nameArg,
		Slug: slugArg,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbgen.Workspace{}, errors.New("workspace slug already taken")
		}
		return dbgen.Workspace{}, err
	}
	return row, nil
}

// LeaveWorkspace removes the caller from wsID. Caller must currently be a
// member (ErrForbidden if not). If caller is the sole remaining owner the
// call is rejected with ErrLastOwner to prevent orphaning the workspace.
func (s *Workspace) LeaveWorkspace(ctx context.Context, wsID, caller uuid.UUID) error {
	role, err := s.RoleFor(ctx, wsID, caller)
	if err != nil {
		if errors.Is(err, ErrNotMember) {
			return ErrForbidden
		}
		return err
	}
	if role == RoleOwner {
		n, err := s.q.CountWorkspaceOwners(ctx, wsID)
		if err != nil {
			return err
		}
		if n <= 1 {
			return ErrLastOwner
		}
	}
	return s.q.DeleteMember(ctx, dbgen.DeleteMemberParams{
		WorkspaceID: wsID, UserID: caller,
	})
}

// ListRuntimes returns daemon runtimes for the workspace if caller is a member.
func (s *Workspace) ListRuntimes(ctx context.Context, wsID, caller uuid.UUID, rt *Runtime) ([]dbgen.AgentRuntime, error) {
	if err := s.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	return rt.ListByWorkspace(ctx, wsID)
}
