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

var (
	ErrSelfTarget     = errors.New("friend: cannot target self")
	ErrAlreadyFriends = errors.New("friend: already friends")
	ErrRequestExists  = errors.New("friend: request already pending")
	ErrBlockedByMe    = errors.New("friend: target is blocked by you")
	ErrBlockedByPeer  = errors.New("friend: blocked by peer")
	ErrNotFriends     = errors.New("friend: not friends")
)

type UserSummary struct {
	ID                 uuid.UUID `json:"id"`
	Name               string    `json:"name"`
	Email              string    `json:"email"`
	AvatarURL          *string   `json:"avatar_url,omitempty"`
	RelationshipStatus string    `json:"relationship_status"`
}

const (
	RelNone            = "none"
	RelPendingOutgoing = "pending_outgoing"
	RelPendingIncoming = "pending_incoming"
	RelAccepted        = "accepted"
	RelBlockedByMe     = "blocked_by_me"
	RelBlockedByThem   = "blocked_by_them"
)

type Friend struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
}

func NewFriend(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus) *Friend {
	return &Friend{pool: pool, q: q, bus: bus}
}

func (s *Friend) SearchUserByEmail(ctx context.Context, caller uuid.UUID, email string) (UserSummary, error) {
	u, err := s.q.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return UserSummary{}, ErrUserNotFound
		}
		return UserSummary{}, err
	}
	if u.ID == caller {
		// caller searching for self — return with RelNone
		var ap *string
		if u.AvatarUrl.Valid {
			v := u.AvatarUrl.String
			ap = &v
		}
		return UserSummary{ID: u.ID, Name: u.Name, Email: u.Email, AvatarURL: ap, RelationshipStatus: RelNone}, nil
	}
	row, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: caller, Column2: u.ID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return UserSummary{}, err
	}
	var relRow *dbgen.UserRelationship
	if err == nil {
		relRow = &row
	}
	// Leakage prevention: if peer has blocked me, pretend the user doesn't exist.
	if relRow != nil && relRow.Status == "blocked" && relRow.ActorID == u.ID {
		return UserSummary{}, ErrUserNotFound
	}
	var ap *string
	if u.AvatarUrl.Valid {
		v := u.AvatarUrl.String
		ap = &v
	}
	return UserSummary{
		ID: u.ID, Name: u.Name, Email: u.Email, AvatarURL: ap,
		RelationshipStatus: relationshipStatusFor(relRow, caller),
	}, nil
}

func (s *Friend) Block(ctx context.Context, userID, otherID uuid.UUID) error {
	if userID == otherID {
		return ErrSelfTarget
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	if err := qtx.UpsertBlockRelationship(ctx, dbgen.UpsertBlockRelationshipParams{Column1: userID, Column2: otherID}); err != nil {
		return err
	}
	if err := qtx.DeleteInvitationsBetweenUsers(ctx, dbgen.DeleteInvitationsBetweenUsersParams{InviteeUserID: userID, InviterUserID: otherID}); err != nil {
		return err
	}
	return tx.Commit(ctx)
	// Note: no events emitted for either side — block is silent (per spec).
}

// relationshipStatusFor returns the caller-relative status string for the row.
// Returns RelNone if row is nil.
func relationshipStatusFor(row *dbgen.UserRelationship, caller uuid.UUID) string {
	if row == nil {
		return RelNone
	}
	switch row.Status {
	case "accepted":
		return RelAccepted
	case "blocked":
		if row.ActorID == caller {
			return RelBlockedByMe
		}
		return RelBlockedByThem
	case "pending":
		if row.ActorID == caller {
			return RelPendingOutgoing
		}
		return RelPendingIncoming
	}
	return RelNone
}

func (s *Friend) SendRequest(ctx context.Context, fromID, toID uuid.UUID) error {
	if fromID == toID {
		return ErrSelfTarget
	}
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: fromID, Column2: toID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err == nil {
		switch rel.Status {
		case "accepted":
			return ErrAlreadyFriends
		case "pending":
			return ErrRequestExists
		case "blocked":
			if rel.ActorID == fromID {
				return ErrBlockedByMe
			}
			return ErrBlockedByPeer
		}
	}
	if err := s.q.UpsertPendingRelationship(ctx, dbgen.UpsertPendingRelationshipParams{Column1: fromID, Column2: toID}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.FriendRequestSent, Scope: realtime.ScopeUser, ID: toID,
		Payload: map[string]any{"from_id": fromID},
	})
	return nil
}

func (s *Friend) AcceptRequest(ctx context.Context, userID, fromID uuid.UUID) error {
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: userID, Column2: fromID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFriends
		}
		return err
	}
	if rel.Status != "pending" || rel.ActorID != fromID {
		return ErrNotFriends
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	if err := qtx.SetRelationshipAccepted(ctx, dbgen.SetRelationshipAcceptedParams{
		Column1: userID, Column2: fromID, ActorID: userID,
	}); err != nil {
		return err
	}
	if _, err := qtx.GetOrCreateConversation(ctx, dbgen.GetOrCreateConversationParams{Column1: userID, Column2: fromID}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.FriendRequestAccepted, Scope: realtime.ScopeUser, ID: fromID,
		Payload: map[string]any{"by_user_id": userID},
	})
	return nil
}

func (s *Friend) DeclineRequest(ctx context.Context, userID, fromID uuid.UUID) error {
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: userID, Column2: fromID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if rel.Status != "pending" || rel.ActorID != fromID {
		return nil
	}
	if err := s.q.DeleteRelationship(ctx, dbgen.DeleteRelationshipParams{Column1: userID, Column2: fromID}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.FriendRequestDeclined, Scope: realtime.ScopeUser, ID: fromID,
		Payload: map[string]any{"by_user_id": userID},
	})
	return nil
}

func (s *Friend) ListPendingRequests(ctx context.Context, userID uuid.UUID) ([]UserSummary, error) {
	rows, err := s.q.ListIncomingPendingRequests(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		var ap *string
		if r.AvatarUrl.Valid {
			v := r.AvatarUrl.String
			ap = &v
		}
		// Caller-relative ID = the other party (not us)
		other := r.UserLo
		if other == userID {
			other = r.UserHi
		}
		out = append(out, UserSummary{
			ID: other, Name: r.Name, Email: r.Email, AvatarURL: ap,
			RelationshipStatus: RelPendingIncoming,
		})
	}
	return out, nil
}

func (s *Friend) ListFriends(ctx context.Context, userID uuid.UUID) ([]UserSummary, error) {
	rows, err := s.q.ListFriends(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		var ap *string
		if r.AvatarUrl.Valid {
			v := r.AvatarUrl.String
			ap = &v
		}
		out = append(out, UserSummary{
			ID: r.OtherID, Name: r.Name, Email: r.Email, AvatarURL: ap,
			RelationshipStatus: RelAccepted,
		})
	}
	return out, nil
}

func (s *Friend) RemoveFriend(ctx context.Context, userID, otherID uuid.UUID) error {
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: userID, Column2: otherID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFriends
		}
		return err
	}
	if rel.Status != "accepted" {
		return ErrNotFriends
	}
	if err := s.q.DeleteRelationship(ctx, dbgen.DeleteRelationshipParams{Column1: userID, Column2: otherID}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.FriendRemoved, Scope: realtime.ScopeUser, ID: otherID,
		Payload: map[string]any{"by_user_id": userID},
	})
	return nil
}

func (s *Friend) Unblock(ctx context.Context, userID, otherID uuid.UUID) error {
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: userID, Column2: otherID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if rel.Status != "blocked" || rel.ActorID != userID {
		return nil
	}
	return s.q.DeleteRelationship(ctx, dbgen.DeleteRelationshipParams{Column1: userID, Column2: otherID})
}

func (s *Friend) ListBlocked(ctx context.Context, userID uuid.UUID) ([]UserSummary, error) {
	rows, err := s.q.ListBlockedByMe(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]UserSummary, 0, len(rows))
	for _, r := range rows {
		var ap *string
		if r.AvatarUrl.Valid {
			v := r.AvatarUrl.String
			ap = &v
		}
		out = append(out, UserSummary{
			ID: r.OtherID, Name: r.Name, Email: r.Email, AvatarURL: ap,
			RelationshipStatus: RelBlockedByMe,
		})
	}
	return out, nil
}
