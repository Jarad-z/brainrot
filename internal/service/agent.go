package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
	"github.com/zhangtema/brainrot/pkg/protocol"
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

// Skills constants and helpers. Each skill is materialized by the daemon
// into <workdir>/.claude/skills/<name>/SKILL.md as loose files under the
// card-level shared workdir, which claude auto-discovers at startup (no
// --bare, no --plugin-dir). Defense in depth: this regex is
// mirrored in internal/daemon/backend/claude as well, because the daemon
// must not trust snapshot contents blindly (path-traversal protection).
const (
	skillsMaxCount       = 20
	skillContentMaxBytes = 64 * 1024 // 64 KB
)

var skillNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// SkillInput is the service-layer view of a single skill. Mirrors
// protocol.SkillSpec so handler code can pass through transparently.
type SkillInput struct {
	Name        string
	Description string
	Content     string
}

func validateSkills(skills []SkillInput) error {
	if len(skills) > skillsMaxCount {
		return fmt.Errorf("skills: 数量 %d 超过上限 %d", len(skills), skillsMaxCount)
	}
	seen := make(map[string]bool, len(skills))
	for i, s := range skills {
		if !skillNameRE.MatchString(s.Name) {
			return fmt.Errorf("skills[%d].name=%q 非法（必须匹配 ^[a-z][a-z0-9_-]{0,63}$）", i, s.Name)
		}
		if isReservedPluginItemName(s.Name) {
			return fmt.Errorf("skills[%d].name=%q 是 Windows 保留文件名，请换一个", i, s.Name)
		}
		if seen[s.Name] {
			return fmt.Errorf("skills[%d].name=%q 与前一个 skill 重名", i, s.Name)
		}
		seen[s.Name] = true
		if len(s.Content) > skillContentMaxBytes {
			return fmt.Errorf("skills[%d]=%q content 体积 %d 字节超过单 skill 上限 %d", i, s.Name, len(s.Content), skillContentMaxBytes)
		}
	}
	return nil
}

// marshalAgentSnapshot builds the wire-format agent_snapshot blob from a DB
// row. The DB row carries JSONB fields as raw []byte, which json.Marshal
// would otherwise encode as base64 strings (silently breaking roundtrip
// into protocol.AgentSnapshot). This helper decodes those columns into
// their typed shapes first, so downstream daemon code sees real maps/slices.
//
// Hooks is the only field that stays raw on the snapshot — daemon writes
// it verbatim to hooks.json and a round-trip would lose author-significant
// formatting (key order, comments stripped, etc.). The empty-object form
// "{}" is treated as absent so the daemon early-returns cleanly.
func marshalAgentSnapshot(a dbgen.Agent) ([]byte, error) {
	snap := protocol.AgentSnapshot{
		ID:           a.ID,
		Handle:       a.Handle,
		Name:         a.Name,
		Model:        a.Model.String,
		Instructions: a.Instructions,
		PluginName:   a.PluginName.String,
	}
	// Unmarshal errors here mean the DB row is somehow corrupted (or was
	// hand-edited). Log so the operator can find out, but ship the
	// partially-decoded snapshot — the daemon will treat the missing field
	// as "empty" rather than blowing up the whole run.
	if len(a.CustomEnv) > 0 {
		if err := json.Unmarshal(a.CustomEnv, &snap.CustomEnv); err != nil {
			log.Printf("agent_snapshot %s: custom_env decode failed: %v", a.ID, err)
		}
	}
	if len(a.CustomArgs) > 0 {
		if err := json.Unmarshal(a.CustomArgs, &snap.CustomArgs); err != nil {
			log.Printf("agent_snapshot %s: custom_args decode failed: %v", a.ID, err)
		}
	}
	if len(a.McpConfig) > 0 {
		if err := json.Unmarshal(a.McpConfig, &snap.MCPConfig); err != nil {
			log.Printf("agent_snapshot %s: mcp_config decode failed: %v", a.ID, err)
		}
	}
	if len(a.Skills) > 0 {
		if err := json.Unmarshal(a.Skills, &snap.Skills); err != nil {
			log.Printf("agent_snapshot %s: skills decode failed: %v", a.ID, err)
		}
	}
	if len(a.Commands) > 0 {
		if err := json.Unmarshal(a.Commands, &snap.Commands); err != nil {
			log.Printf("agent_snapshot %s: commands decode failed: %v", a.ID, err)
		}
	}
	if len(a.Subagents) > 0 {
		if err := json.Unmarshal(a.Subagents, &snap.Subagents); err != nil {
			log.Printf("agent_snapshot %s: subagents decode failed: %v", a.ID, err)
		}
	}
	if len(a.Hooks) > 0 && !isEmptyJSONObject(a.Hooks) {
		snap.Hooks = json.RawMessage(a.Hooks)
	}
	return json.Marshal(snap)
}

// isEmptyJSONObject reports whether raw decodes (after whitespace) to {}.
// Avoids a json.Unmarshal in the common-case "DB default" path.
func isEmptyJSONObject(raw []byte) bool {
	sawOpen := false
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		case '{':
			if sawOpen {
				return false
			}
			sawOpen = true
		case '}':
			return sawOpen
		default:
			return false
		}
	}
	return false
}

// marshalSkillsJSON encodes the skill list for the agent.skills JSONB column.
// nil/empty inputs become "[]" so the NOT NULL default is satisfied without
// special-casing on the caller side.
func marshalSkillsJSON(skills []SkillInput) ([]byte, error) {
	if len(skills) == 0 {
		return []byte("[]"), nil
	}
	out := make([]protocol.SkillSpec, len(skills))
	for i, s := range skills {
		out[i] = protocol.SkillSpec{Name: s.Name, Description: s.Description, Content: s.Content}
	}
	return json.Marshal(out)
}

// marshalCommandsJSON / marshalSubagentsJSON: same shape and rules as
// marshalSkillsJSON — nil/empty → "[]" to satisfy the NOT NULL JSONB default.
func marshalCommandsJSON(in []CommandInput) ([]byte, error) {
	if len(in) == 0 {
		return []byte("[]"), nil
	}
	out := make([]protocol.CommandSpec, len(in))
	for i, c := range in {
		out[i] = protocol.CommandSpec{Name: c.Name, Description: c.Description, Content: c.Content}
	}
	return json.Marshal(out)
}

func marshalSubagentsJSON(in []SubagentInput) ([]byte, error) {
	if len(in) == 0 {
		return []byte("[]"), nil
	}
	out := make([]protocol.SubagentSpec, len(in))
	for i, s := range in {
		out[i] = protocol.SubagentSpec{Name: s.Name, Description: s.Description, Content: s.Content}
	}
	return json.Marshal(out)
}

// marshalHooksJSON normalizes the hooks blob for storage. nil/empty raw
// becomes "{}" to satisfy NOT NULL DEFAULT '{}'. A non-empty raw is stored
// verbatim — validateHooks has already enforced "must be a JSON object" by
// the time we get here.
func marshalHooksJSON(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return []byte("{}")
	}
	return []byte(raw)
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
	Skills       []SkillInput
	Commands     []CommandInput
	Subagents    []SubagentInput
	// Hooks is the verbatim hooks.json blob. nil = leave the DB at the
	// "{}" default; a non-empty JSON object is stored as-is. See
	// validateHooks for the (small) checks we apply.
	Hooks      json.RawMessage
	PluginName string
}

// CommandInput / SubagentInput mirror protocol.{Command,Subagent}Spec on
// the service side so handler code can pass through transparently.
type CommandInput struct {
	Name        string
	Description string
	Content     string
}

type SubagentInput struct {
	Name        string
	Description string
	Content     string
}

type Agent struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	ws   *Workspace
}

func NewAgent(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace) *Agent {
	return &Agent{pool: pool, q: q, ws: ws}
}

// requireAgentOwner returns nil iff the caller is the user that owns the
// runtime the agent runs on. agents are a per-user resource — only the
// publisher can modify or archive theirs. Workspace owners do not get an
// override (deliberate; if a member leaves the workspace, their agents go
// with them). An unbound agent (runtimeID == nil) has no owner-runtime and can
// never pass this check, so it returns ErrForbidden (a permission error, not a
// crash).
func (a *Agent) requireAgentOwner(ctx context.Context, runtimeID *uuid.UUID, caller uuid.UUID) error {
	if runtimeID == nil {
		return ErrForbidden
	}
	r, err := a.q.GetRuntime(ctx, *runtimeID)
	if err != nil {
		return err
	}
	if r.UserID != caller {
		return ErrForbidden
	}
	return nil
}

func (a *Agent) Create(ctx context.Context, caller uuid.UUID, in AgentInput) (dbgen.Agent, error) {
	// Must be a workspace member at all (any role) AND must own the runtime
	// they're publishing on. The runtime ownership check enforces that
	// members can only publish agents on their own machine.
	if err := a.ws.requireRole(ctx, in.WorkspaceID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return dbgen.Agent{}, err
	}
	if err := a.requireAgentOwner(ctx, &in.RuntimeID, caller); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateHandle(in.Handle); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateInstructions(in.Instructions); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateModel(in.Model); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentArgs(in.CustomArgs); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentEnv(in.CustomEnv); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateMCPConfig(in.MCPConfig); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateSkills(in.Skills); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateCommands(in.Commands); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateSubagents(in.Subagents); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateHooks(in.Hooks); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validatePluginName(in.PluginName); err != nil {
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
	skillsJSON, err := marshalSkillsJSON(in.Skills)
	if err != nil {
		return dbgen.Agent{}, err
	}
	commandsJSON, err := marshalCommandsJSON(in.Commands)
	if err != nil {
		return dbgen.Agent{}, err
	}
	subagentsJSON, err := marshalSubagentsJSON(in.Subagents)
	if err != nil {
		return dbgen.Agent{}, err
	}
	hooksJSON := marshalHooksJSON(in.Hooks)

	row, err := a.q.CreateAgent(ctx, dbgen.CreateAgentParams{
		WorkspaceID:  in.WorkspaceID,
		RuntimeID:    &in.RuntimeID,
		Handle:       in.Handle,
		Name:         in.Name,
		AvatarUrl:    textOrNull(in.AvatarURL),
		Description:  in.Description,
		Instructions: in.Instructions,
		Model:        textOrNull(in.Model),
		CustomEnv:    envJSON,
		CustomArgs:   argsJSON,
		McpConfig:    mcpJSON,
		Skills:       skillsJSON,
		PluginName:   textOrNull(in.PluginName),
		Commands:     commandsJSON,
		Subagents:    subagentsJSON,
		Hooks:        hooksJSON,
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
// caller must own the runtime the agent runs on (self-only).
func (a *Agent) Update(ctx context.Context, caller, agentID uuid.UUID, in AgentInput) (dbgen.Agent, error) {
	cur, err := a.q.GetAgent(ctx, agentID)
	if err != nil {
		return dbgen.Agent{}, err
	}
	if err := a.requireAgentOwner(ctx, cur.RuntimeID, caller); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateInstructions(in.Instructions); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateModel(in.Model); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentArgs(in.CustomArgs); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateAgentEnv(in.CustomEnv); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateMCPConfig(in.MCPConfig); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateSkills(in.Skills); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateCommands(in.Commands); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateSubagents(in.Subagents); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validateHooks(in.Hooks); err != nil {
		return dbgen.Agent{}, err
	}
	if err := validatePluginName(in.PluginName); err != nil {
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
	skillsJSON, err := marshalSkillsJSON(in.Skills)
	if err != nil {
		return dbgen.Agent{}, err
	}
	commandsJSON, err := marshalCommandsJSON(in.Commands)
	if err != nil {
		return dbgen.Agent{}, err
	}
	subagentsJSON, err := marshalSubagentsJSON(in.Subagents)
	if err != nil {
		return dbgen.Agent{}, err
	}
	hooksJSON := marshalHooksJSON(in.Hooks)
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
		Skills:       skillsJSON,
		PluginName:   textOrNull(in.PluginName),
		Commands:     commandsJSON,
		Subagents:    subagentsJSON,
		Hooks:        hooksJSON,
	})
}

func (a *Agent) Archive(ctx context.Context, agentID, caller uuid.UUID) error {
	row, err := a.q.GetAgent(ctx, agentID)
	if err != nil {
		return err
	}
	if err := a.requireAgentOwner(ctx, row.RuntimeID, caller); err != nil {
		return err
	}
	return a.q.ArchiveAgent(ctx, agentID)
}

// _ keeps pgtype imported even if unused after refactors.
var _ = pgtype.Text{}

// AgentRef abstracts "an agent callable in this workspace" — either owned by
// the workspace (IsInstalled=false) or installed from marketplace
// (IsInstalled=true). Either way Agent is the publisher's real DB row, so
// runtime/instructions/etc. are always the canonical source; only the handle
// can be rewritten by the install's alias.
//
// RuntimeOnline is hydrated at list time from the agent's runtime row so the
// frontend can render presence without a second cross-workspace fetch. For
// installed agents, the publisher's runtime lives in a different workspace and
// is therefore invisible to the consumer's GET /workspaces/{wsId}/runtimes —
// bundling presence here is the only way the consumer can know the upstream
// daemon is up. On any error fetching the runtime row, defaults to false
// (graceful: equivalent to "treat as offline").
type AgentRef struct {
	Agent           dbgen.Agent
	EffectiveHandle string
	IsInstalled     bool
	InstallID       *uuid.UUID
	RuntimeOnline   bool
}

// ListAvailableAgents returns every agent that can be @-mentioned in wsID:
// the workspace's own (non-archived) agents plus any marketplace installs,
// with alias handles resolved. Caller must be a workspace member (any role).
//
// Installed agents whose source has been archived are filtered out — keeps
// the @-completion list honest even when a publisher archives upstream.
func (a *Agent) ListAvailableAgents(ctx context.Context, wsID, callerID uuid.UUID) ([]AgentRef, error) {
	if err := a.ws.requireRole(ctx, wsID, callerID, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	own, err := a.q.ListAgentsByWorkspace(ctx, wsID)
	if err != nil {
		return nil, err
	}
	// Single ws-scoped runtime fetch reused for every own agent — avoids N+1
	// GetRuntime calls. Installs need per-agent GetRuntime since their runtimes
	// live in other workspaces.
	wsRuntimes, err := a.q.ListRuntimesByWorkspace(ctx, wsID)
	if err != nil {
		return nil, err
	}
	runtimeOnlineByID := make(map[uuid.UUID]bool, len(wsRuntimes))
	for _, rt := range wsRuntimes {
		runtimeOnlineByID[rt.ID] = rt.Online
	}
	out := make([]AgentRef, 0, len(own))
	for _, ag := range own {
		online := false
		if ag.RuntimeID != nil {
			online = runtimeOnlineByID[*ag.RuntimeID]
		}
		out = append(out, AgentRef{
			Agent: ag, EffectiveHandle: ag.Handle, IsInstalled: false,
			RuntimeOnline: online,
		})
	}
	installs, err := a.q.ListInstallsByWorkspace(ctx, wsID)
	if err != nil {
		return nil, err
	}
	for _, r := range installs {
		if r.SourceArchived {
			continue
		}
		// We need the FULL Agent row (instructions, custom_env, mcp_config,
		// etc.) for the dispatcher to run against the publisher's runtime —
		// the install row carries only display fields. Re-fetch per install;
		// N is small (a workspace can have at most ~dozens of installs).
		full, ferr := a.q.GetAgent(ctx, r.SourceAgentID)
		if ferr != nil {
			continue // tolerate race / missing source
		}
		eff := full.Handle
		if r.AliasHandle.Valid {
			eff = r.AliasHandle.String
		}
		instID := r.ID
		// Publisher's runtime is in another workspace, so it's not in the
		// per-ws map. One extra fetch per install (accepted: same N+1 budget
		// as the existing GetAgent above; installs are bounded by ~dozens).
		online := false
		if full.RuntimeID != nil {
			if rt, rerr := a.q.GetRuntime(ctx, *full.RuntimeID); rerr == nil {
				online = rt.Online
			}
		}
		out = append(out, AgentRef{
			Agent: full, EffectiveHandle: eff, IsInstalled: true, InstallID: &instID,
			RuntimeOnline: online,
		})
	}
	return out, nil
}
