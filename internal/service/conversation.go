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

type DirectMessage struct {
	ID             uuid.UUID  `json:"id"`
	ConversationID uuid.UUID  `json:"conversation_id"`
	SenderID       *uuid.UUID `json:"sender_id"`
	Body           string     `json:"body"`
	CreatedAt      time.Time  `json:"created_at"`
}

type Conversation struct {
	pool   *pgxpool.Pool
	q      *dbgen.Queries
	bus    *events.Bus
	friend *Friend
}

func NewConversation(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus, fr *Friend) *Conversation {
	return &Conversation{pool: pool, q: q, bus: bus, friend: fr}
}

func (s *Conversation) Send(ctx context.Context, senderID, peerID uuid.UUID, body string) (DirectMessage, error) {
	if body == "" {
		return DirectMessage{}, ErrInvalidArg
	}
	rel, err := s.q.GetRelationship(ctx, dbgen.GetRelationshipParams{Column1: senderID, Column2: peerID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DirectMessage{}, ErrNotFriends
		}
		return DirectMessage{}, err
	}
	if rel.Status == "blocked" {
		return DirectMessage{}, ErrBlockedByPeer
	}
	if rel.Status != "accepted" {
		return DirectMessage{}, ErrNotFriends
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return DirectMessage{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)
	conv, err := qtx.GetOrCreateConversation(ctx, dbgen.GetOrCreateConversationParams{Column1: senderID, Column2: peerID})
	if err != nil {
		return DirectMessage{}, err
	}
	row, err := qtx.InsertDirectMessage(ctx, dbgen.InsertDirectMessageParams{
		ConversationID: conv.ID, SenderID: &senderID, Body: body,
	})
	if err != nil {
		return DirectMessage{}, err
	}
	if err := qtx.TouchConversationLastMessageAt(ctx, conv.ID); err != nil {
		return DirectMessage{}, err
	}
	// Mark sender's own read state up to message creation time (so unread count for self is 0).
	if err := qtx.UpsertReadState(ctx, dbgen.UpsertReadStateParams{
		ConversationID: conv.ID, UserID: senderID, LastReadAt: row.CreatedAt,
	}); err != nil {
		return DirectMessage{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DirectMessage{}, err
	}
	dm := DirectMessage{
		ID:             row.ID,
		ConversationID: row.ConversationID,
		SenderID:       row.SenderID,
		Body:           row.Body,
		CreatedAt:      row.CreatedAt,
	}
	payload := map[string]any{
		"conversation_id": dm.ConversationID,
		"message":         dm,
	}
	s.bus.Publish(events.Event{Type: events.DirectMessageSent, Scope: realtime.ScopeUser, ID: peerID, Payload: payload})
	s.bus.Publish(events.Event{Type: events.DirectMessageSent, Scope: realtime.ScopeUser, ID: senderID, Payload: payload})
	return dm, nil
}
