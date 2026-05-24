package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type WorkspaceInvitation struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
	ws   *Workspace
	fr   *Friend
}

func NewWorkspaceInvitation(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus, ws *Workspace, fr *Friend) *WorkspaceInvitation {
	return &WorkspaceInvitation{pool: pool, q: q, bus: bus, ws: ws, fr: fr}
}

func (s *WorkspaceInvitation) CreateInvitation(ctx context.Context, wsID, inviterID, inviteeID uuid.UUID, role string) error {
	if err := s.ws.requireRole(ctx, wsID, inviterID, RoleOwner); err != nil {
		return err
	}
	if role != RoleOwner && role != RoleEditor && role != RoleViewer {
		return ErrInvalidArg
	}
	if inviterID == inviteeID {
		return ErrSelfTarget
	}
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: inviterID, Column2: inviteeID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFriends
		}
		return err
	}
	if rel.Status == "blocked" {
		if rel.ActorID == inviteeID {
			return ErrInviteeBlockedInviter
		}
		return ErrBlockedByMe
	}
	if rel.Status != "accepted" {
		return ErrNotFriends
	}
	// Already a member?
	if _, err := s.q.GetMemberRole(ctx, dbgen.GetMemberRoleParams{WorkspaceID: wsID, UserID: inviteeID}); err == nil {
		return ErrInviteeAlreadyMember
	}
	row, err := s.q.CreateWorkspaceInvitation(ctx, dbgen.CreateWorkspaceInvitationParams{
		WorkspaceID: wsID, InviteeUserID: inviteeID, InviterUserID: inviterID, Role: role,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return ErrRequestExists
		}
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationCreated, Scope: realtime.ScopeUser, ID: inviteeID,
		Payload: map[string]any{
			"invitation_id": row.ID,
			"workspace_id":  wsID,
			"inviter_id":    inviterID,
			"role":          role,
		},
	})
	return nil
}

type InvitationView struct {
	ID            uuid.UUID `json:"id"`
	WorkspaceID   uuid.UUID `json:"workspace_id"`
	WorkspaceName string    `json:"workspace_name"`
	WorkspaceSlug string    `json:"workspace_slug"`
	InviterID     uuid.UUID `json:"inviter_id"`
	InviterName   string    `json:"inviter_name"`
	InviteeID     uuid.UUID `json:"invitee_id"`
	InviteeName   string    `json:"invitee_name,omitempty"`
	InviteeEmail  string    `json:"invitee_email,omitempty"`
	Role          string    `json:"role"`
	CreatedAt     time.Time `json:"created_at"`
}

func (s *WorkspaceInvitation) ListIncomingInvitations(ctx context.Context, userID uuid.UUID) ([]InvitationView, error) {
	rows, err := s.q.ListIncomingInvitations(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]InvitationView, 0, len(rows))
	for _, r := range rows {
		out = append(out, InvitationView{
			ID: r.ID, WorkspaceID: r.WorkspaceID,
			WorkspaceName: r.WorkspaceName, WorkspaceSlug: r.WorkspaceSlug,
			InviterID: r.InviterUserID, InviterName: r.InviterName,
			InviteeID: r.InviteeUserID,
			Role:      r.Role, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

func (s *WorkspaceInvitation) ListWorkspaceInvitations(ctx context.Context, wsID, callerID uuid.UUID) ([]InvitationView, error) {
	if err := s.ws.requireRole(ctx, wsID, callerID, RoleOwner); err != nil {
		return nil, err
	}
	rows, err := s.q.ListWorkspaceInvitations(ctx, wsID)
	if err != nil {
		return nil, err
	}
	out := make([]InvitationView, 0, len(rows))
	for _, r := range rows {
		out = append(out, InvitationView{
			ID: r.ID, WorkspaceID: r.WorkspaceID,
			InviterID: r.InviterUserID,
			InviteeID: r.InviteeUserID, InviteeName: r.InviteeName, InviteeEmail: r.InviteeEmail,
			Role: r.Role, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}

func (s *WorkspaceInvitation) AcceptInvitation(ctx context.Context, invID, userID uuid.UUID) error {
	inv, err := s.q.GetWorkspaceInvitation(ctx, invID)
	if err != nil {
		return ErrInvitationNotFound
	}
	if inv.InviteeUserID != userID {
		return ErrForbidden
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	if err := qtx.AddMember(ctx, dbgen.AddMemberParams{
		WorkspaceID: inv.WorkspaceID, UserID: userID, Role: inv.Role,
	}); err != nil {
		if isUniqueViolation(err) {
			// already a member: still delete invitation
			_ = qtx.DeleteWorkspaceInvitation(ctx, invID)
			return tx.Commit(ctx)
		}
		return err
	}
	if err := qtx.DeleteWorkspaceInvitation(ctx, invID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationAccepted, Scope: realtime.ScopeUser, ID: inv.InviterUserID,
		Payload: map[string]any{"invitation_id": invID, "workspace_id": inv.WorkspaceID, "by_user_id": userID},
	})
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationAccepted, Scope: realtime.ScopeWorkspace, ID: inv.WorkspaceID,
		Payload: map[string]any{"user_id": userID, "role": inv.Role},
	})
	return nil
}

func (s *WorkspaceInvitation) DeclineInvitation(ctx context.Context, invID, userID uuid.UUID) error {
	inv, err := s.q.GetWorkspaceInvitation(ctx, invID)
	if err != nil {
		return ErrInvitationNotFound
	}
	if inv.InviteeUserID != userID {
		return ErrForbidden
	}
	if err := s.q.DeleteWorkspaceInvitation(ctx, invID); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationDeclined, Scope: realtime.ScopeUser, ID: inv.InviterUserID,
		Payload: map[string]any{"invitation_id": invID, "workspace_id": inv.WorkspaceID, "by_user_id": userID},
	})
	return nil
}

func (s *WorkspaceInvitation) RevokeInvitation(ctx context.Context, invID, callerID uuid.UUID) error {
	inv, err := s.q.GetWorkspaceInvitation(ctx, invID)
	if err != nil {
		return ErrInvitationNotFound
	}
	if err := s.ws.requireRole(ctx, inv.WorkspaceID, callerID, RoleOwner); err != nil {
		return err
	}
	if err := s.q.DeleteWorkspaceInvitation(ctx, invID); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.WorkspaceInvitationRevoked, Scope: realtime.ScopeUser, ID: inv.InviteeUserID,
		Payload: map[string]any{"invitation_id": invID, "workspace_id": inv.WorkspaceID},
	})
	return nil
}
