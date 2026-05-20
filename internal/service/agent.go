package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// Instructions is the agent-scoped equivalent of Claude Code's CLAUDE.md:
// long-lived project/persona guidance injected as part of the system prompt
// on every run. The hard limit rejects pastes that would silently bloat
// every run's token cost; the warn limit is exposed to clients (via
// AgentView.InstructionsBytes) so they can render a soft warning without
// blocking the save.
const (
	instructionsHardLimit = 32 * 1024 // 32 KB — reject
	instructionsWarnLimit = 8 * 1024  //  8 KB — soft warn (exposed via response)
)

func validateInstructions(s string) error {
	if n := len(s); n > instructionsHardLimit {
		return fmt.Errorf("instructions: 内容过长 %d 字节，上限 %d 字节，请精简后保存", n, instructionsHardLimit)
	}
	return nil
}

type AgentInput struct {
	WorkspaceID  uuid.UUID
	RuntimeID    uuid.UUID
	Handle       string
	Name         string
	AvatarURL    string
	Description  string
	Instructions string
	Model        string
	CustomEnv    map[string]string
	CustomArgs   []string
	MCPConfig    map[string]any
}

type Agent struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	ws   *Workspace
}

func NewAgent(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace) *Agent {
	return &Agent{pool: pool, q: q, ws: ws}
}

func (a *Agent) Create(ctx context.Context, caller uuid.UUID, in AgentInput) (dbgen.Agent, error) {
	if err := a.ws.requireRole(ctx, in.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateHandle(in.Handle); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateInstructions(in.Instructions); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentArgs(in.CustomArgs); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentEnv(in.CustomEnv); err != nil {
		return dbgen.Agent{}, err
	}
	if in.CustomEnv == nil {
		in.CustomEnv = map[string]string{}
	}
	if in.CustomArgs == nil {
		in.CustomArgs = []string{}
	}
	if in.MCPConfig == nil {
		in.MCPConfig = map[string]any{}
	}
	envJSON, err := json.Marshal(in.CustomEnv)
	if err != nil {
		return dbgen.Agent{}, err
	}
	argsJSON, err := json.Marshal(in.CustomArgs)
	if err != nil {
		return dbgen.Agent{}, err
	}
	mcpJSON, err := json.Marshal(in.MCPConfig)
	if err != nil {
		return dbgen.Agent{}, err
	}

	row, err := a.q.CreateAgent(ctx, dbgen.CreateAgentParams{
		WorkspaceID:  in.WorkspaceID,
		RuntimeID:    in.RuntimeID,
		Handle:       in.Handle,
		Name:         in.Name,
		AvatarUrl:    textOrNull(in.AvatarURL),
		Description:  in.Description,
		Instructions: in.Instructions,
		Model:        textOrNull(in.Model),
		CustomEnv:    envJSON,
		CustomArgs:   argsJSON,
		McpConfig:    mcpJSON,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbgen.Agent{}, errors.New("agent: handle already taken in this workspace")
		}
		return dbgen.Agent{}, err
	}
	return row, nil
}

func (a *Agent) Get(ctx context.Context, agentID uuid.UUID) (dbgen.Agent, error) {
	return a.q.GetAgent(ctx, agentID)
}

// ListByWorkspace returns agents in a workspace. Member-only.
// caller=uuid.Nil bypasses the role check; this is only used by internal
// daemons / test fixtures that already operate inside a privileged context.
func (a *Agent) ListByWorkspace(ctx context.Context, wsID uuid.UUID, caller uuid.UUID) ([]dbgen.Agent, error) {
	if caller != uuid.Nil {
		if err := a.ws.requireRole(ctx, wsID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
			return nil, err
		}
	}
	return a.q.ListAgentsByWorkspace(ctx, wsID)
}

// Update mutates everything except workspace_id / runtime_id / handle. The
// caller must be owner or editor in the agent's workspace.
func (a *Agent) Update(ctx context.Context, caller, agentID uuid.UUID, in AgentInput) (dbgen.Agent, error) {
	cur, err := a.q.GetAgent(ctx, agentID)
	if err != nil {
		return dbgen.Agent{}, err
	}
	if err := a.ws.requireRole(ctx, cur.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateInstructions(in.Instructions); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentArgs(in.CustomArgs); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentEnv(in.CustomEnv); err != nil {
		return dbgen.Agent{}, err
	}
	if in.CustomEnv == nil {
		in.CustomEnv = map[string]string{}
	}
	if in.CustomArgs == nil {
		in.CustomArgs = []string{}
	}
	if in.MCPConfig == nil {
		in.MCPConfig = map[string]any{}
	}
	envJSON, err := json.Marshal(in.CustomEnv)
	if err != nil {
		return dbgen.Agent{}, err
	}
	argsJSON, err := json.Marshal(in.CustomArgs)
	if err != nil {
		return dbgen.Agent{}, err
	}
	mcpJSON, err := json.Marshal(in.MCPConfig)
	if err != nil {
		return dbgen.Agent{}, err
	}
	return a.q.UpdateAgent(ctx, dbgen.UpdateAgentParams{
		ID:           agentID,
		Name:         in.Name,
		AvatarUrl:    textOrNull(in.AvatarURL),
		Description:  in.Description,
		Instructions: in.Instructions,
		Model:        textOrNull(in.Model),
		CustomEnv:    envJSON,
		CustomArgs:   argsJSON,
		McpConfig:    mcpJSON,
	})
}

func (a *Agent) Archive(ctx context.Context, agentID, caller uuid.UUID) error {
	row, err := a.q.GetAgent(ctx, agentID)
	if err != nil {
		return err
	}
	if err := a.ws.requireRole(ctx, row.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	return a.q.ArchiveAgent(ctx, agentID)
}

// _ keeps pgtype imported even if unused after refactors.
var _ = pgtype.Text{}
