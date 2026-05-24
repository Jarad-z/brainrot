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
