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
	"github.com/zhangtema/brainrot/internal/wire"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// AgentView mirrors dbgen.Agent but with the three jsonb columns decoded into
// their typed Go shapes. Defined as a flat struct (not by embedding) to avoid
// duplicate-tag collisions between the embedded []byte fields and the decoded
// values.
type AgentView struct {
	ID           uuid.UUID   `json:"id"`
	WorkspaceID  uuid.UUID   `json:"workspace_id"`
	RuntimeID    uuid.UUID   `json:"runtime_id"`
	Handle       string      `json:"handle"`
	Name         string      `json:"name"`
	AvatarURL    pgtype.Text `json:"avatar_url"`
	Description  string      `json:"description"`
	PluginName   string      `json:"plugin_name,omitempty"`
	Instructions string      `json:"instructions"`
	// InstructionsBytes is len(Instructions), exposed so clients can render a
	// soft warning banner when the value approaches the hard limit without
	// having to compute the byte length themselves.
	InstructionsBytes int               `json:"instructions_bytes"`
	BackendType       string            `json:"backend_type"`
	Model             pgtype.Text       `json:"model"`
	CustomEnv         map[string]string `json:"custom_env"`
	CustomArgs        []string          `json:"custom_args"`
	McpConfig         map[string]any    `json:"mcp_config"`
	Skills            []skillView       `json:"skills"`
	Archived          bool              `json:"archived"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
}

type skillView struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content"`
}

func toAgentView(a dbgen.Agent) AgentView {
	v := AgentView{
		ID:                a.ID,
		WorkspaceID:       a.WorkspaceID,
		RuntimeID:         a.RuntimeID,
		Handle:            a.Handle,
		Name:              a.Name,
		AvatarURL:         a.AvatarUrl,
		Description:       a.Description,
		PluginName:        a.PluginName.String,
		Instructions:      a.Instructions,
		InstructionsBytes: len(a.Instructions),
		BackendType:       a.BackendType,
		Model:             a.Model,
		Archived:          a.Archived,
		CreatedAt:         a.CreatedAt,
		UpdatedAt:         a.UpdatedAt,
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
	if len(a.Skills) > 0 {
		_ = json.Unmarshal(a.Skills, &v.Skills)
	}
	if v.Skills == nil {
		v.Skills = []skillView{}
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

// MessageView is re-exported from internal/wire so both handler (REST) and
// service (WS) layers can produce identical wire shapes.
type MessageView = wire.MessageView

func toMessageView(m dbgen.Message) MessageView         { return wire.ToMessageView(m) }
func toMessageViews(msgs []dbgen.Message) []MessageView { return wire.ToMessageViews(msgs) }
