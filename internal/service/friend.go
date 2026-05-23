package service

import (
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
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
