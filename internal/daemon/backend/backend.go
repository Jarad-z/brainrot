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
