// Package handler — jsonb.go projects sqlc-generated rows (whose jsonb columns
// are []byte and would serialize as base64) into wire views where those
// columns are decoded objects. Frontend clients can then read the values
// directly without an explicit base64+JSON.parse step.
package handler

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// AgentView mirrors dbgen.Agent but with the three jsonb columns decoded into
// their typed Go shapes. Defined as a flat struct (not by embedding) to avoid
// duplicate-tag collisions between the embedded []byte fields and the decoded
// values.
type AgentView struct {
	ID           uuid.UUID         `json:"id"`
	WorkspaceID  uuid.UUID         `json:"workspace_id"`
	RuntimeID    uuid.UUID         `json:"runtime_id"`
	Handle       string            `json:"handle"`
	Name         string            `json:"name"`
	AvatarURL    pgtype.Text       `json:"avatar_url"`
	Description  string            `json:"description"`
	Instructions string            `json:"instructions"`
	BackendType  string            `json:"backend_type"`
	Model        pgtype.Text       `json:"model"`
	CustomEnv    map[string]string `json:"custom_env"`
	CustomArgs   []string          `json:"custom_args"`
	McpConfig    map[string]any    `json:"mcp_config"`
	Archived     bool              `json:"archived"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

func toAgentView(a dbgen.Agent) AgentView {
	v := AgentView{
		ID:           a.ID,
		WorkspaceID:  a.WorkspaceID,
		RuntimeID:    a.RuntimeID,
		Handle:       a.Handle,
		Name:         a.Name,
		AvatarURL:    a.AvatarUrl,
		Description:  a.Description,
		Instructions: a.Instructions,
		BackendType:  a.BackendType,
		Model:        a.Model,
		Archived:     a.Archived,
		CreatedAt:    a.CreatedAt,
		UpdatedAt:    a.UpdatedAt,
	}
	if len(a.CustomEnv) > 0 {
		_ = json.Unmarshal(a.CustomEnv, &v.CustomEnv)
	}
	if v.CustomEnv == nil {
		v.CustomEnv = map[string]string{}
	}
	if len(a.CustomArgs) > 0 {
		_ = json.Unmarshal(a.CustomArgs, &v.CustomArgs)
	}
	if v.CustomArgs == nil {
		v.CustomArgs = []string{}
	}
	if len(a.McpConfig) > 0 {
		_ = json.Unmarshal(a.McpConfig, &v.McpConfig)
	}
	if v.McpConfig == nil {
		v.McpConfig = map[string]any{}
	}
	return v
}

func toAgentViews(agents []dbgen.Agent) []AgentView {
	out := make([]AgentView, 0, len(agents))
	for _, a := range agents {
		out = append(out, toAgentView(a))
	}
	return out
}

// MessageView is the same idea for messages: content and metadata are decoded
// jsonb so they appear as real objects in the wire JSON.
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

func toMessageView(m dbgen.Message) MessageView {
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

func toMessageViews(msgs []dbgen.Message) []MessageView {
	out := make([]MessageView, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, toMessageView(m))
	}
	return out
}
