package backend

import (
	"context"
	"encoding/json"
)

type Task struct {
	RunID        string
	WorkspaceID  string
	TaskCardID   string
	AgentID      string
	AgentHandle  string
	AgentName    string
	Instructions string
	Model        string
	CustomEnv    map[string]string
	CustomArgs   []string
	MCPConfig    map[string]any
	Skills       []SkillSpec
	Commands     []CommandSpec
	Subagents    []SubagentSpec
	// Hooks is the verbatim hooks.json blob (raw JSON object). Empty means
	// the daemon writes no hooks file. See protocol.AgentSnapshot.Hooks for
	// the trust model.
	Hooks       json.RawMessage
	PluginName  string
	SessionID   string
	TriggerText string
	History     []HistoryMessage
	// AssetsDir is an absolute path on the daemon host to a directory
	// containing the current project's reference files. Empty when there are
	// no assets (or reconciliation failed and we want the run to continue
	// without them). When non-empty the claude backend passes it via --add-dir
	// so the CLI sandbox allows reads from outside cwd, and mentions the path
	// in the system prompt so the agent knows where to look.
	AssetsDir string
	// ArtifactsDir is an absolute path to the per-project shared artifact
	// pool — every task card's outputs in this project, organized under
	// <cardShort>-<title>/ subdirectories. Same --add-dir + prompt-mention
	// pattern as AssetsDir. Empty when the project has no artifacts yet
	// or reconciliation failed.
	ArtifactsDir string
	// Plugins is the list of attached plugins the daemon must unpack
	// alongside the agent's own Skills/Commands/Subagents/Hooks into
	// <workdir>/.claude/. Each entry carries enough info to (a) fetch the
	// zip from the server with sha256 verification, (b) unpack its
	// skills/commands/agents/hooks as LOOSE files into the workdir tree
	// (no namespace prefix), (c) record it in task_context.md.
	Plugins []PluginAttachment
	// ProjectID / WorkspaceID identifiers carried for task_context.md.
	// (TaskCardID is already above; WorkspaceID too. ProjectID is the only
	// new addition.)
	ProjectID string
	// BrainrotToken is a short-lived PAT (~2h TTL) minted by the server for
	// the runtime owner. Backend implementations must inject it into the
	// spawned agent's env as BRAINROT_TOKEN so the agent's in-workdir
	// `brainrot ...` CLI calls authenticate. Empty means mint failed
	// upstream — backend should still spawn the agent (only CLI calls will
	// 401). NEVER write this to disk or log it.
	BrainrotToken string
}

// PluginAttachment mirrors protocol.PluginAttachment daemon-side.
// VersionID and PluginName are the two fields the daemon actually consumes
// during overlay; the rest is metadata for task_context.md / logging.
//
// CachedZipPath is set by the daemon runner before invoking the backend:
// the zip has been fetched and sha256-verified into the daemon-level cache,
// and the backend simply reads this local file. Empty CachedZipPath means
// the runner could not fetch (network error, server returned 404) — the
// backend should log + skip this entry, not fail the whole task.
type PluginAttachment struct {
	PluginID       string
	VersionID      string
	PluginName     string
	Version        string
	Manifest       json.RawMessage
	ChecksumSHA256 string
	CachedZipPath  string
}

// SkillSpec mirrors protocol.SkillSpec on the daemon side so backend
// implementations don't import the protocol package directly. Kept in sync
// by hand — the field set is small and rarely changes.
type SkillSpec struct {
	Name        string
	Description string
	Content     string
}

// CommandSpec mirrors protocol.CommandSpec daemon-side. See above.
type CommandSpec struct {
	Name        string
	Description string
	Content     string
}

// SubagentSpec mirrors protocol.SubagentSpec daemon-side. See above.
type SubagentSpec struct {
	Name        string
	Description string
	Content     string
}

type HistoryMessage struct {
	Role    string
	Content string
}

type Event struct {
	Type    string
	Seq     int
	Payload json.RawMessage
	DelayMs int
}

type ApprovalDecision string

const (
	ApprovalApproved ApprovalDecision = "approved"
	ApprovalDenied   ApprovalDecision = "denied"
	ApprovalTimeout  ApprovalDecision = "timeout"
)

type Backend interface {
	Execute(ctx context.Context, workdir string, task Task, onEvent func(Event)) error
	WriteApproval(approvalID string, decision ApprovalDecision)
}
