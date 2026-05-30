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
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/wire"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// AgentView mirrors dbgen.Agent but with the jsonb columns decoded into
// their typed Go shapes. Defined as a flat struct (not by embedding) to
// avoid duplicate-tag collisions between the embedded []byte fields and
// the decoded values.
type AgentView struct {
	ID          uuid.UUID `json:"id"`
	WorkspaceID uuid.UUID `json:"workspace_id"`
	// RuntimeID is null for an unbound agent (e.g. a freshly forked template
	// agent not yet claimed by a daemon). Pointer + omitempty so the wire
	// carries `null`/absent rather than a misleading zero UUID. Matches the
	// nullable agent.runtime_id column (migration 000015).
	RuntimeID    *uuid.UUID  `json:"runtime_id"`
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
	Commands          []commandView     `json:"commands"`
	Subagents         []subagentView    `json:"subagents"`
	// Hooks is the raw hooks.json blob, decoded to a generic JSON value so
	// the frontend gets a usable object instead of a base64 string. nil
	// when the agent has no hooks configured (the DB "{}" default is
	// preserved as an empty object on the wire for symmetry with skills).
	Hooks      map[string]any `json:"hooks"`
	Archived   bool           `json:"archived"`
	Visibility string         `json:"visibility"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
}

// AgentRefView extends AgentView with marketplace-install metadata for the
// in-workspace agent list (own + installed). On the wire the marketplace
// fields are siblings of the agent fields — the embedded AgentView is
// flattened by json's anonymous-field promotion. Fields:
//   - effective_handle: COALESCE(install.alias_handle, agent.handle); what
//     gets @-mentioned in this workspace.
//   - is_installed:     false for own agents, true for marketplace installs.
//   - install_id:       set only when is_installed=true; null otherwise.
//
// We also override WorkspaceID with the *workspace this row is being viewed
// from* (the install target) rather than the publisher's workspace, so the
// frontend doesn't need a special-case to know "is this agent ours in the
// current ws?". For own agents the two are identical anyway.
type AgentRefView struct {
	AgentView
	EffectiveHandle      string     `json:"effective_handle"`
	IsInstalled          bool       `json:"is_installed"`
	InstallID            *uuid.UUID `json:"install_id,omitempty"`
	PublisherWorkspaceID uuid.UUID  `json:"publisher_workspace_id"`
	// RuntimeOnline is hydrated by the service so the frontend doesn't need
	// to cross-reference the consumer's per-workspace runtimes list (which
	// can't see the publisher's runtime for installed agents).
	RuntimeOnline bool `json:"runtime_online"`
}

type skillView struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content"`
}

type commandView struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content"`
}

type subagentView struct {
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
		Visibility:        a.Visibility,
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
	if len(a.Commands) > 0 {
		_ = json.Unmarshal(a.Commands, &v.Commands)
	}
	if v.Commands == nil {
		v.Commands = []commandView{}
	}
	if len(a.Subagents) > 0 {
		_ = json.Unmarshal(a.Subagents, &v.Subagents)
	}
	if v.Subagents == nil {
		v.Subagents = []subagentView{}
	}
	if len(a.Hooks) > 0 {
		_ = json.Unmarshal(a.Hooks, &v.Hooks)
	}
	if v.Hooks == nil {
		v.Hooks = map[string]any{}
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

// toAgentRefView projects a service.AgentRef (own-or-installed) into the
// wire view. wsID is the workspace this list is being viewed from — for
// installs we rewrite WorkspaceID to wsID so the frontend can treat the
// list as "agents in *this* workspace" without re-cross-referencing.
// PublisherWorkspaceID preserves the original ownership so the UI can still
// show provenance ("installed from <publisher>").
func toAgentRefView(ref service.AgentRef, wsID uuid.UUID) AgentRefView {
	av := toAgentView(ref.Agent)
	publisherWS := ref.Agent.WorkspaceID
	if ref.IsInstalled {
		av.WorkspaceID = wsID
	}
	return AgentRefView{
		AgentView:            av,
		EffectiveHandle:      ref.EffectiveHandle,
		IsInstalled:          ref.IsInstalled,
		InstallID:            ref.InstallID,
		PublisherWorkspaceID: publisherWS,
		RuntimeOnline:        ref.RuntimeOnline,
	}
}

func toAgentRefViews(refs []service.AgentRef, wsID uuid.UUID) []AgentRefView {
	out := make([]AgentRefView, 0, len(refs))
	for _, r := range refs {
		out = append(out, toAgentRefView(r, wsID))
	}
	return out
}

// MessageView is re-exported from internal/wire so both handler (REST) and
// service (WS) layers can produce identical wire shapes.
type MessageView = wire.MessageView

func toMessageView(m dbgen.Message) MessageView         { return wire.ToMessageView(m) }
func toMessageViews(msgs []dbgen.Message) []MessageView { return wire.ToMessageViews(msgs) }
