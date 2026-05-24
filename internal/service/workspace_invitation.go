package service

import (
	"context"
	"errors"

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
