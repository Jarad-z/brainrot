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

type ConvSummary struct {
	ID                 uuid.UUID   `json:"id"`
	Peer               UserSummary `json:"peer"`
	LastMessagePreview *string     `json:"last_message_preview,omitempty"`
	LastMessageAt      *time.Time  `json:"last_message_at,omitempty"`
	UnreadCount        int64       `json:"unread_count"`
}

func (s *Conversation) ListConversations(ctx context.Context, userID uuid.UUID) ([]ConvSummary, error) {
	rows, err := s.q.ListConversationsForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]ConvSummary, 0, len(rows))
	for _, r := range rows {
		var ap *string
		if r.PeerAvatarUrl.Valid {
			v := r.PeerAvatarUrl.String
			ap = &v
		}
		var preview *string
		if r.LastMessagePreview != "" {
			v := r.LastMessagePreview
			preview = &v
		}
		out = append(out, ConvSummary{
			ID: r.ID,
			Peer: UserSummary{
				ID: r.PeerID, Name: r.PeerName, Email: r.PeerEmail, AvatarURL: ap,
				RelationshipStatus: RelAccepted,
			},
			LastMessagePreview: preview,
			LastMessageAt:      r.LastMessageAt,
			UnreadCount:        r.UnreadCount,
		})
	}
	return out, nil
}

func (s *Conversation) MarkRead(ctx context.Context, userID, convID uuid.UUID, upTo time.Time) error {
	conv, err := s.q.GetConversation(ctx, convID)
	if err != nil {
		return ErrForbidden
	}
	if conv.UserLo != userID && conv.UserHi != userID {
		return ErrForbidden
	}
	if upTo.IsZero() {
		upTo = time.Now()
	}
	if err := s.q.UpsertReadState(ctx, dbgen.UpsertReadStateParams{
		ConversationID: convID, UserID: userID, LastReadAt: upTo,
	}); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: events.ConversationRead, Scope: realtime.ScopeUser, ID: userID,
		Payload: map[string]any{"conversation_id": convID, "last_read_at": upTo},
	})
	return nil
}

func (s *Conversation) GetMessages(ctx context.Context, userID, convID uuid.UUID, before time.Time, limit int) ([]DirectMessage, error) {
	conv, err := s.q.GetConversation(ctx, convID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrForbidden
		}
		return nil, err
	}
	if conv.UserLo != userID && conv.UserHi != userID {
		return nil, ErrForbidden
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var beforeArg *time.Time
	if !before.IsZero() {
		bv := before
		beforeArg = &bv
	}
	rows, err := s.q.GetMessagesBefore(ctx, dbgen.GetMessagesBeforeParams{
		ConversationID: convID, Before: beforeArg, Lim: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]DirectMessage, 0, len(rows))
	for _, r := range rows {
		out = append(out, DirectMessage{
			ID: r.ID, ConversationID: r.ConversationID, SenderID: r.SenderID,
			Body: r.Body, CreatedAt: r.CreatedAt,
		})
	}
	return out, nil
}
