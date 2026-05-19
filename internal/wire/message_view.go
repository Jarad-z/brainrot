// Package wire holds DTOs used on the HTTP/WS wire that need to be
// constructed by both the handler layer (REST responses) and the service
// layer (WS event payloads).
package wire

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type MessageView struct {
	ID            uuid.UUID      `json:"id"`
	TaskCardID    uuid.UUID      `json:"task_card_id"`
	Role          string         `json:"role"`
	AuthorUserID  *uuid.UUID     `json:"author_user_id"`
	AuthorAgentID *uuid.UUID     `json:"author_agent_id"`
	Content       map[string]any `json:"content"`
	TaskRunID     *uuid.UUID     `json:"task_run_id"`
	Seq           pgtype.Int4    `json:"seq"`
	Metadata      map[string]any `json:"metadata"`
	CreatedAt     time.Time      `json:"created_at"`
}

func ToMessageView(m dbgen.Message) MessageView {
	v := MessageView{
		ID:            m.ID,
		TaskCardID:    m.TaskCardID,
		Role:          m.Role,
		AuthorUserID:  m.AuthorUserID,
		AuthorAgentID: m.AuthorAgentID,
		TaskRunID:     m.TaskRunID,
		Seq:           m.Seq,
		CreatedAt:     m.CreatedAt,
	}
	if len(m.Content) > 0 {
		_ = json.Unmarshal(m.Content, &v.Content)
	}
	if v.Content == nil {
		v.Content = map[string]any{}
	}
	if len(m.Metadata) > 0 {
		_ = json.Unmarshal(m.Metadata, &v.Metadata)
	}
	if v.Metadata == nil {
		v.Metadata = map[string]any{}
	}
	return v
}

func ToMessageViews(msgs []dbgen.Message) []MessageView {
	out := make([]MessageView, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, ToMessageView(m))
	}
	return out
}
