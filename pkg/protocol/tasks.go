package protocol

import (
	"encoding/json"

	"github.com/google/uuid"
)

// ClaimedTask is what server returns from /api/daemon/claim.
type ClaimedTask struct {
	RunID         uuid.UUID        `json:"run_id"`
	TaskCardID    uuid.UUID        `json:"task_card_id"`
	WorkspaceID   uuid.UUID        `json:"workspace_id"`
	ProjectID     uuid.UUID        `json:"project_id"`
	AgentSnapshot AgentSnapshot    `json:"agent_snapshot"`
	TriggerText   string           `json:"trigger_text"`
	History       []HistoryMessage `json:"history"`
	SessionID     string           `json:"session_id,omitempty"`
	WorkdirHint   string           `json:"workdir_hint,omitempty"`
	// Assets is the current set of project assets at claim time. The daemon
	// reconciles its local per-project cache against this list before
	// launching the agent CLI (downloads missing, deletes extras, re-fetches
	// on sha256 mismatch). Empty slice = the project has no assets, also
	// meaning "clear the local cache".
	Assets []AssetRef `json:"assets"`
	// Artifacts is the cross-card artifact manifest: every non-excluded
	// artifact produced by any task card in this project. Daemon reconciles
	// these into _projects/<pid>/artifacts/<cardShort>-<title>/<filename>
	// and exposes the directory to the agent via --add-dir, so a card can
	// see the outputs of every other card in the same project. The card's
	// OWN artifacts are included too (semantics A — agents see the full
	// project memory, not "everyone else's stuff").
	Artifacts []ArtifactRef `json:"artifacts"`
	// Plugins is the set of plugins attached to this agent that the daemon
	// must overlay onto its .brainrot-plugin/ tree (alongside the agent's
	// own intrinsics in AgentSnapshot.Skills/Commands/...). Daemon fetches
	// each version's zip via GET /api/daemon/plugins/{ver_id}/blob and
	// verifies sha256 against ChecksumSHA256 before unpacking. Empty slice
	// means no plugins attached → daemon writes only the agent intrinsics
	// (existing behaviour).
	Plugins []PluginAttachment `json:"plugins"`
}

// PluginAttachment is the per-task projection of one row of agent_plugin
// JOIN plugin_install JOIN plugin_version. Carries everything the daemon
// needs to fetch + verify + overlay the plugin without further DB calls.
// PluginName is the manifest "name" (matches plugin.json), used as the
// namespace prefix for skill / command / subagent disk paths.
type PluginAttachment struct {
	PluginID       uuid.UUID       `json:"plugin_id"`
	VersionID      uuid.UUID       `json:"version_id"`
	PluginName     string          `json:"plugin_name"`
	Version        string          `json:"version"`
	Manifest       json.RawMessage `json:"manifest"`
	ChecksumSHA256 string          `json:"checksum_sha256"`
}

// AssetRef is the manifest entry for a single project asset. Carries only
// metadata; the daemon fetches bytes via
// GET /api/daemon/projects/{project_id}/assets/{asset_id}.
type AssetRef struct {
	ID       uuid.UUID `json:"id"`
	Filename string    `json:"filename"`
	Sha256   string    `json:"sha256"`
	Size     int64     `json:"size"`
	MimeType string    `json:"mime_type,omitempty"`
}

// ArtifactRef is the manifest entry for a cross-card artifact. TaskCardID
// and CardTitle let the daemon place the file under a human-readable
// subdirectory in the per-project artifact pool; Filename retains any
// workdir-relative subpath the agent wrote (e.g. "src/foo.go").
// Bytes flow via GET /api/daemon/artifacts/{artifact_id}.
type ArtifactRef struct {
	ID         uuid.UUID `json:"id"`
	TaskCardID uuid.UUID `json:"task_card_id"`
	CardTitle  string    `json:"card_title"`
	Filename   string    `json:"filename"`
	Sha256     string    `json:"sha256"`
	Size       int64     `json:"size"`
	MimeType   string    `json:"mime_type,omitempty"`
}

type AgentSnapshot struct {
	ID           uuid.UUID         `json:"id"`
	Handle       string            `json:"handle"`
	Name         string            `json:"name"`
	Model        string            `json:"model,omitempty"`
	Instructions string            `json:"instructions"`
	CustomEnv    map[string]string `json:"custom_env"`
	CustomArgs   []string          `json:"custom_args"`
	MCPConfig    map[string]any    `json:"mcp_config"`
	Skills       []SkillSpec       `json:"skills,omitempty"`
	Commands     []CommandSpec     `json:"commands,omitempty"`
	Subagents    []SubagentSpec    `json:"subagents,omitempty"`
	// Hooks is the verbatim hooks.json blob (must decode to a JSON object).
	// Daemon-side it is written to <plugin>/hooks/hooks.json without semantic
	// validation — owner self-responsibility model (agent owner == runtime
	// owner today, so any command in here runs on their own daemon host).
	// A future PluginHub / cross-user install path will need a different
	// trust model before relaxing this assumption.
	Hooks      json.RawMessage `json:"hooks,omitempty"`
	PluginName string          `json:"plugin_name,omitempty"`
}

// SkillSpec is a single agent-scoped skill bundle. The daemon materializes
// each one as <isolated_home>/.brainrot-plugin/skills/<name>/SKILL.md
// inside a per-(card, agent) plugin tree, which the CLI loads explicitly
// via --plugin-dir under --bare mode (auto-discovery is off by design).
type SkillSpec struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content"`
}

// CommandSpec is a single agent-scoped slash command. Materialized as
// <plugin>/commands/<name>.md. Content is the full markdown including any
// frontmatter (daemon does not parse it).
type CommandSpec struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content"`
}

// SubagentSpec is a single agent-scoped subagent. Materialized as
// <plugin>/agents/<name>.md. Content is the full markdown including the
// frontmatter (model, tools, description) — daemon does not parse.
type SubagentSpec struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content"`
}

type HistoryMessage struct {
	Role    string `json:"role"`
	Author  string `json:"author"`
	Content string `json:"content"`
}

type MessageReport struct {
	Seq     int            `json:"seq"`
	Role    string         `json:"role"`
	Content map[string]any `json:"content"`
}

type CompleteReq struct {
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

type ApprovalReq struct {
	ToolName         string         `json:"tool_name"`
	ToolInput        map[string]any `json:"tool_input"`
	ExpiresInSeconds int            `json:"expires_in_seconds"`
}

type ApprovalResp struct {
	ApprovalID uuid.UUID `json:"approval_id"`
}
