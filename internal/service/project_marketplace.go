package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// Project-marketplace error sentinels. Kept in this file (not errors.go) so the
// feature's surface stays in one place — matches marketplace.go / plugin.go.
var (
	ErrTemplateNotPublic = errors.New("project marketplace: template not public")
	ErrTemplateNoVersion = errors.New("project marketplace: template has no source project")
	ErrTemplateNotFound  = errors.New("project marketplace: template not found")
)

// ProjectForked is the fanout event type emitted when a template is forked into
// a target workspace (Task 11). Declared here so the publish/fork feature keeps
// its event names co-located.
const ProjectForked = "project.forked"

// ProjectMarketplace owns the project-template publish/fork lifecycle.
// (The publish/search/fork methods are added in later tasks; this skeleton
// carries the deps buildManifest needs.)
type ProjectMarketplace struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
	ws   *Workspace
	ag   *Agent
	proj *Project
}

func NewProjectMarketplace(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus, ws *Workspace, ag *Agent, proj *Project) *ProjectMarketplace {
	return &ProjectMarketplace{pool: pool, q: q, bus: bus, ws: ws, ag: ag, proj: proj}
}

// PublishTemplate creates (or returns the existing) template row whose source is
// the given project. Caller must be owner/editor of the project's workspace.
// Publishing is idempotent for a given source project: a second call returns the
// same template row rather than creating a duplicate. Name/description default to
// the project's own name/description when the args are empty. Note: this only
// creates the template shell — it does NOT freeze a version. Call
// PushTemplateVersion to snapshot the manifest, and SetVisibility to make it
// public (templates start private).
func (s *ProjectMarketplace) PublishTemplate(ctx context.Context, projectID, callerID uuid.UUID, name, desc string) (dbgen.ProjectTemplate, error) {
	project, err := s.q.GetProject(ctx, projectID)
	if err != nil {
		return dbgen.ProjectTemplate{}, err
	}
	if err := s.ws.requireRole(ctx, project.WorkspaceID, callerID, RoleOwner, RoleEditor); err != nil {
		return dbgen.ProjectTemplate{}, err
	}

	// Reuse the existing template for this source project if there is one.
	existing, err := s.q.GetTemplateBySourceProject(ctx, dbgen.GetTemplateBySourceProjectParams{
		SourceProjectID:  &projectID,
		OwnerWorkspaceID: project.WorkspaceID,
	})
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return dbgen.ProjectTemplate{}, err
	}

	if name == "" {
		name = project.Name
	}
	if desc == "" {
		desc = project.Description
	}

	return s.q.CreateProjectTemplate(ctx, dbgen.CreateProjectTemplateParams{
		SourceProjectID:  &projectID,
		OwnerWorkspaceID: project.WorkspaceID,
		Name:             name,
		Description:      desc,
		CreatedBy:        callerID,
	})
}

// PushTemplateVersion freezes the template's source project into an immutable
// manifest version and points the template's latest_version_id at it. Caller
// must be owner/editor of the owning workspace. Returns ErrTemplateNoVersion if
// the template has no source project to freeze. The version insert and the
// latest-version update run in one transaction so a template never advertises a
// latest_version_id that doesn't exist. A duplicate version string for the same
// template is rejected (unique violation → clear error).
func (s *ProjectMarketplace) PushTemplateVersion(ctx context.Context, templateID, callerID uuid.UUID, version string) (dbgen.ProjectTemplateVersion, error) {
	tpl, err := s.q.GetProjectTemplate(ctx, templateID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.ProjectTemplateVersion{}, ErrTemplateNotFound
		}
		return dbgen.ProjectTemplateVersion{}, err
	}
	if err := s.ws.requireRole(ctx, tpl.OwnerWorkspaceID, callerID, RoleOwner, RoleEditor); err != nil {
		return dbgen.ProjectTemplateVersion{}, err
	}
	if tpl.SourceProjectID == nil {
		return dbgen.ProjectTemplateVersion{}, ErrTemplateNoVersion
	}

	manifest, err := s.buildManifest(ctx, *tpl.SourceProjectID)
	if err != nil {
		return dbgen.ProjectTemplateVersion{}, err
	}
	bytes, err := CanonicalManifestBytes(manifest)
	if err != nil {
		return dbgen.ProjectTemplateVersion{}, err
	}
	checksum := ChecksumSHA256(bytes)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.ProjectTemplateVersion{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	ver, err := qtx.CreateProjectTemplateVersion(ctx, dbgen.CreateProjectTemplateVersionParams{
		TemplateID:     templateID,
		Version:        version,
		Manifest:       bytes,
		ChecksumSha256: checksum,
		CreatedBy:      callerID,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbgen.ProjectTemplateVersion{}, errors.New("project marketplace: version already exists")
		}
		return dbgen.ProjectTemplateVersion{}, err
	}

	if err := qtx.SetTemplateLatestVersion(ctx, dbgen.SetTemplateLatestVersionParams{
		ID:              templateID,
		LatestVersionID: &ver.ID,
	}); err != nil {
		return dbgen.ProjectTemplateVersion{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return dbgen.ProjectTemplateVersion{}, err
	}
	return ver, nil
}

// SetVisibility flips a template between public and private. Caller must be
// owner/editor of the owning workspace. Going public stamps published_at the
// first time (the SQL COALESCEs so re-publishing doesn't bump it).
func (s *ProjectMarketplace) SetVisibility(ctx context.Context, templateID, callerID uuid.UUID, public bool) error {
	tpl, err := s.q.GetProjectTemplate(ctx, templateID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTemplateNotFound
		}
		return err
	}
	if err := s.ws.requireRole(ctx, tpl.OwnerWorkspaceID, callerID, RoleOwner, RoleEditor); err != nil {
		return err
	}
	vis := "private"
	if public {
		vis = "public"
	}
	return s.q.SetTemplateVisibility(ctx, dbgen.SetTemplateVisibilityParams{
		ID:         templateID,
		Visibility: vis,
	})
}

// ListByWorkspace returns every (non-archived) template owned by the workspace.
// Any member (owner/editor/viewer) may view — the template list is part of
// "what can this workspace publish/fork from".
func (s *ProjectMarketplace) ListByWorkspace(ctx context.Context, wsID, callerID uuid.UUID) ([]dbgen.ProjectTemplate, error) {
	if err := s.ws.requireRole(ctx, wsID, callerID, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	return s.q.ListTemplatesByWorkspace(ctx, wsID)
}

// PublicTemplateView is the project-marketplace card / detail shape — minimum
// disclosure, mirroring PublicAgentView. It surfaces enough to judge what a
// template provides (agent count, card titles, each agent's capability NAMES +
// descriptions) but NEVER the IP: no agent instructions, no hook bodies, no MCP
// config, no skill / command / subagent CONTENT. Search (list) results leave the
// heavy fields (AgentCount / CardTitles / Agents / Versions) empty — the detail
// call (GetPublicTemplate) fills them by unmarshaling the latest manifest.
type PublicTemplateView struct {
	ID                 uuid.UUID  `json:"id"`
	Name               string     `json:"name"`
	Description        string     `json:"description"`
	PublishedAt        *time.Time `json:"published_at,omitempty"`
	PublisherID        uuid.UUID  `json:"publisher_id"`
	PublisherName      string     `json:"publisher_name"`
	PublisherAvatarURL *string    `json:"publisher_avatar_url,omitempty"`
	AgentCount         int        `json:"agent_count"`
	CardTitles         []string   `json:"card_titles"`
	// Agents is the per-agent capability summary (names + descriptions only).
	Agents []TemplateAgentSummary `json:"agents"`
	// Versions is the published version history (newest first). Empty on the
	// search/list projection.
	Versions []TemplateVersionSummary `json:"versions,omitempty"`
}

// TemplateAgentSummary is the marketplace-safe projection of a manifest agent:
// handle + name plus the NAME/DESCRIPTION of each skill / command / subagent.
// Instructions, hook bodies, MCP config, and skill/command/subagent CONTENT are
// deliberately absent — same IP boundary as PublicAgentView.
type TemplateAgentSummary struct {
	Handle    string              `json:"handle"`
	Name      string              `json:"name"`
	Skills    []PluginItemSummary `json:"skills"`
	Commands  []PluginItemSummary `json:"commands"`
	Subagents []PluginItemSummary `json:"subagents"`
}

// TemplateVersionSummary is a single published version, with no manifest body.
type TemplateVersionSummary struct {
	ID        uuid.UUID `json:"id"`
	Version   string    `json:"version"`
	CreatedAt time.Time `json:"created_at"`
}

// SearchPublicTemplates returns paginated marketplace cards. An empty query
// returns every public template ordered by published_at DESC. The list
// projection is intentionally lean: it carries the publisher + id/name/
// description/published_at only, leaving AgentCount / CardTitles / Agents /
// Versions zero — the detail call (GetPublicTemplate) fills those by reading the
// latest manifest, so search never has to unmarshal a manifest per row.
func (s *ProjectMarketplace) SearchPublicTemplates(ctx context.Context, q string, limit, offset int32) ([]PublicTemplateView, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	var qarg pgtype.Text
	if q != "" {
		qarg = pgtype.Text{String: q, Valid: true}
	}
	rows, err := s.q.SearchPublicTemplates(ctx, dbgen.SearchPublicTemplatesParams{
		Q: qarg, Lim: limit, Off: offset,
	})
	if err != nil {
		return nil, err
	}
	out := make([]PublicTemplateView, 0, len(rows))
	for _, r := range rows {
		out = append(out, PublicTemplateView{
			ID:                 r.ID,
			Name:               r.Name,
			Description:        r.Description,
			PublishedAt:        r.PublishedAt,
			PublisherID:        r.PublisherID,
			PublisherName:      r.PublisherName,
			PublisherAvatarURL: textPtr(r.PublisherAvatarUrl),
			CardTitles:         []string{},
			Agents:             []TemplateAgentSummary{},
		})
	}
	return out, nil
}

// GetPublicTemplate returns the marketplace detail view. Returns
// ErrTemplateNotPublic if the template doesn't exist, is private, or is archived
// (the query filters all three via WHERE visibility='public' AND archived=false).
// It then enriches the view from the latest frozen manifest: agent count, card
// titles, and each agent's capability summary (names + descriptions only). The
// manifest read is best-effort — a missing/unparseable latest version yields an
// empty capability summary rather than failing the whole call, so a freshly
// published-but-not-yet-versioned template still renders.
func (s *ProjectMarketplace) GetPublicTemplate(ctx context.Context, templateID uuid.UUID) (PublicTemplateView, error) {
	row, err := s.q.GetPublicTemplate(ctx, templateID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PublicTemplateView{}, ErrTemplateNotPublic
		}
		return PublicTemplateView{}, err
	}

	view := PublicTemplateView{
		ID:                 row.ID,
		Name:               row.Name,
		Description:        row.Description,
		PublishedAt:        row.PublishedAt,
		PublisherID:        row.PublisherID,
		PublisherName:      row.PublisherName,
		PublisherAvatarURL: textPtr(row.PublisherAvatarUrl),
		CardTitles:         []string{},
		Agents:             []TemplateAgentSummary{},
		Versions:           []TemplateVersionSummary{},
	}

	// Version history. Tolerate errors (leave Versions empty).
	if vers, err := s.q.ListVersionsByTemplate(ctx, templateID); err == nil {
		for _, v := range vers {
			view.Versions = append(view.Versions, TemplateVersionSummary{
				ID: v.ID, Version: v.Version, CreatedAt: v.CreatedAt,
			})
		}
	}

	// Capability summary from the latest frozen manifest. Best-effort: any
	// failure (no latest version, fetch error, unmarshal error) leaves the
	// summary empty rather than failing the call.
	if row.LatestVersionID != nil {
		if ver, err := s.q.GetProjectTemplateVersion(ctx, *row.LatestVersionID); err == nil {
			var m TemplateManifest
			if err := json.Unmarshal(ver.Manifest, &m); err == nil {
				view.AgentCount = len(m.Agents)
				for _, c := range m.Cards {
					view.CardTitles = append(view.CardTitles, c.Title)
				}
				for _, a := range m.Agents {
					view.Agents = append(view.Agents, TemplateAgentSummary{
						Handle:    a.Handle,
						Name:      a.Name,
						Skills:    summarizeItems(a.Skills),
						Commands:  summarizeItems(a.Commands),
						Subagents: summarizeItems(a.Subagents),
					})
				}
			}
		}
	}

	return view, nil
}

// summarizeItems projects a skills/commands/subagents JSONB blob
// ([{name, description?, content}, ...]) down to the marketplace-safe
// {name, description} pairs. The CONTENT field is deliberately never read here,
// so a misuse downstream can't leak it. Reuses marketplace.go's
// pluginSummariesFromJSONB (same JSONB shape — protocol.SkillSpec /
// CommandSpec / SubagentSpec). Null / parse error → empty slice (not nil) so the
// JSON wire form is [] rather than null.
func summarizeItems(raw json.RawMessage) []PluginItemSummary {
	return pluginSummariesFromJSONB(raw)
}

// textPtr converts a nullable pgtype.Text into a *string (nil when not valid).
// Mirrors the avatar conversion in marketplace.go's row→view mappers.
func textPtr(t pgtype.Text) *string {
	if !t.Valid {
		return nil
	}
	v := t.String
	return &v
}

// buildManifest freezes a project's structure, agents, and full chat history
// into a TemplateManifest. The manifest is portable: agent mentions and
// permission_request payloads are rewritten from per-instance agent UUIDs to
// stable @handles, dangling approval_ids are stripped, and live queue state
// (metadata.queued / promoted_agents) and secrets (custom_env / mcp_config)
// never make it in. A forked copy of the manifest must be inert — see Task 12.
func (s *ProjectMarketplace) buildManifest(ctx context.Context, projectID uuid.UUID) (*TemplateManifest, error) {
	proj, err := s.q.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}

	m := &TemplateManifest{
		Schema: 1,
		Project: ManifestProject{
			Name:        proj.Name,
			Description: proj.Description,
		},
		Cards:  []ManifestCard{},
		Agents: []ManifestAgent{},
	}

	cards, err := s.q.ListTaskCardsForClone(ctx, projectID)
	if err != nil {
		return nil, err
	}

	// Agent discovery is shared across all cards: an agent mentioned in one
	// card needs only one ManifestAgent entry for the whole template.
	agentIDToHandle := map[string]string{} // id.String() -> handle
	addedAgent := map[string]bool{}         // id.String() -> already appended

	for _, card := range cards {
		msgs, err := s.q.ListMessagesByCard(ctx, card.ID)
		if err != nil {
			return nil, err
		}

		// First pass: discover every agent this card references and resolve it to
		// a handle (+ append a ManifestAgent). Two discovery sources:
		//   - mentionedAgentIDs: user-message mentions[] and permission_request
		//     payload.agent_id (pass 2 drops any mention left unresolved here).
		//   - authorAgentID: the author of each agent-role message. An agent that
		//     replied but was never @-mentioned in a still-present user message
		//     would otherwise be missing from the manifest, and the fork could not
		//     reconstruct its messages' authorship. So authoring agents MUST be in
		//     m.Agents too.
		// On GetAgent error (archived or deleted) we skip the id.
		discover := func(agID uuid.UUID) {
			key := agID.String()
			if _, ok := agentIDToHandle[key]; ok {
				return
			}
			ag, err := s.q.GetAgent(ctx, agID)
			if err != nil {
				return // unresolved → mention dropped in pass 2; author handle empty
			}
			agentIDToHandle[key] = ag.Handle
			if !addedAgent[key] {
				addedAgent[key] = true
				m.Agents = append(m.Agents, manifestAgentFrom(ag))
			}
		}
		for _, msg := range msgs {
			for _, agID := range mentionedAgentIDs(msg) {
				discover(agID)
			}
			if msg.Role == "agent" && msg.AuthorAgentID != nil {
				discover(*msg.AuthorAgentID)
			}
		}

		// Second pass: build the portable messages. RunGroup labels ("r1",
		// "r2", …) are assigned per distinct source task_run_id within THIS
		// card, so a fork can regroup history without leaking real run UUIDs.
		runGroupLabels := map[uuid.UUID]string{}
		mc := ManifestCard{
			Title:     card.Title,
			Summary:   card.Summary,
			Status:    "open",
			SortOrder: card.SortOrder,
			Messages:  []ManifestMessage{},
		}
		for _, msg := range msgs {
			mm := ManifestMessage{
				Role:    msg.Role,
				Content: remapContentIDsToHandles(msg.Content, agentIDToHandle),
			}
			if msg.TaskRunID != nil {
				label, ok := runGroupLabels[*msg.TaskRunID]
				if !ok {
					label = runGroupLabel(len(runGroupLabels) + 1)
					runGroupLabels[*msg.TaskRunID] = label
				}
				mm.RunGroup = label
				if msg.Seq.Valid {
					seq := int(msg.Seq.Int32)
					mm.Seq = &seq
				}
			}
			// Record the authoring agent's handle on agent-role messages so a
			// fork can reconstruct authorship (the source author_agent_id is not
			// portable, and plain agent messages carry no author id in content).
			// If the author is unresolved (archived/deleted agent → not in the
			// handle map), leave AgentHandle empty; the fork then skips the
			// message rather than misattributing it.
			if msg.Role == "agent" && msg.AuthorAgentID != nil {
				if h, ok := agentIDToHandle[msg.AuthorAgentID.String()]; ok {
					mm.AgentHandle = h
				}
			}
			mc.Messages = append(mc.Messages, mm)
		}
		m.Cards = append(m.Cards, mc)
	}

	return m, nil
}

// runGroupLabel returns the manifest-local run-group label for the n-th
// distinct task_run_id seen in a card ("r1", "r2", …).
func runGroupLabel(n int) string {
	return "r" + strconv.Itoa(n)
}

// mentionedAgentIDs returns the agent UUIDs a message refers to:
//   - user messages: every id in content.mentions[]
//   - agent messages of type "permission_request": the single payload.agent_id
//
// Other agent content types (assistant_text, tool_use, …) carry no foreign
// agent id, so they contribute none. Parse errors are tolerated: we return
// whatever ids we could extract rather than failing the whole freeze.
func mentionedAgentIDs(msg dbgen.Message) []uuid.UUID {
	var ids []uuid.UUID
	switch msg.Role {
	case "user":
		var c struct {
			Mentions []string `json:"mentions"`
		}
		if err := json.Unmarshal(msg.Content, &c); err != nil {
			return ids
		}
		for _, raw := range c.Mentions {
			if id, err := uuid.Parse(raw); err == nil {
				ids = append(ids, id)
			}
		}
	case "agent":
		var c struct {
			Type    string `json:"type"`
			Payload struct {
				AgentID string `json:"agent_id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(msg.Content, &c); err != nil {
			return ids
		}
		if c.Type == "permission_request" && c.Payload.AgentID != "" {
			if id, err := uuid.Parse(c.Payload.AgentID); err == nil {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// manifestAgentFrom snapshots a live agent into its portable manifest form.
// The JSONB columns are carried verbatim as RawMessage. custom_env / mcp_config
// are moved into the UNTAGGED secret fields so they never serialize but later
// code can tell they existed.
func manifestAgentFrom(ag dbgen.Agent) ManifestAgent {
	out := ManifestAgent{
		Handle:       ag.Handle,
		Name:         ag.Name,
		Description:  ag.Description,
		Instructions: ag.Instructions,
		Skills:       rawOrNull(ag.Skills),
		Commands:     rawOrNull(ag.Commands),
		Subagents:    rawOrNull(ag.Subagents),
		Hooks:        rawOrNull(ag.Hooks),
		CustomArgs:   rawOrNull(ag.CustomArgs),
		customEnv:    rawOrNil(ag.CustomEnv),
		mcpConfig:    rawOrNil(ag.McpConfig),
	}
	if ag.Model.Valid && ag.Model.String != "" {
		mdl := ag.Model.String
		out.Model = &mdl
	}
	return out
}

// rawOrNull normalizes a JSONB []byte column to a RawMessage. An empty column
// becomes JSON null so the serialized manifest is always valid JSON.
func rawOrNull(b []byte) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("null")
	}
	return json.RawMessage(b)
}

// rawOrNil keeps an empty secret column as nil (these never serialize anyway).
func rawOrNil(b []byte) json.RawMessage {
	if len(b) == 0 {
		return nil
	}
	return json.RawMessage(b)
}

// remapContentIDsToHandles rewrites the per-instance agent UUIDs inside a
// message's content to stable @handles so the content is portable into a fork:
//   - content.mentions[]: each id -> its handle (ids not in the map are dropped)
//   - content.payload.agent_id: -> its handle (left as-is if unresolved)
//   - content.payload.approval_id: DELETED — it points at a row in the source
//     workspace and would dangle (or, worse, collide) after a fork.
//
// This is the manifest/content path (NOT the canonical-checksum path), so the
// unmarshal+remarshal round-trip here is fine. Content that doesn't parse as a
// JSON object is returned unchanged.
func remapContentIDsToHandles(content []byte, idToHandle map[string]string) json.RawMessage {
	var obj map[string]any
	if err := json.Unmarshal(content, &obj); err != nil {
		return json.RawMessage(content)
	}

	if rawMentions, ok := obj["mentions"].([]any); ok {
		remapped := make([]any, 0, len(rawMentions))
		for _, v := range rawMentions {
			id, ok := v.(string)
			if !ok {
				continue
			}
			if handle, ok := idToHandle[id]; ok {
				remapped = append(remapped, handle)
			}
			// id not in the map (archived/missing agent) → drop the mention.
		}
		obj["mentions"] = remapped
	}

	if payload, ok := obj["payload"].(map[string]any); ok {
		if rawID, ok := payload["agent_id"].(string); ok {
			if handle, ok := idToHandle[rawID]; ok {
				payload["agent_id"] = handle
			}
			// Unresolved agent_id is left verbatim rather than dropped: unlike a
			// mention, removing it would corrupt the permission_request shape.
		}
		// approval_id points at a source-workspace row — strip it so it can't
		// dangle after a fork.
		delete(payload, "approval_id")
		obj["payload"] = payload
	}

	out, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(content)
	}
	return json.RawMessage(out)
}

// ErrTemplateTampered is returned when a frozen version's stored manifest bytes
// no longer hash to the checksum recorded at freeze time — the version row was
// tampered with (or corrupted) and must not be forked.
var ErrTemplateTampered = errors.New("project marketplace: template manifest checksum mismatch")

// ForkTemplate clones a published template into the target workspace as a fresh
// project + agents + cards + FULL chat history, all re-grounded so it inserts
// cleanly and the daemon never re-runs the cloned history. Everything happens in
// a single transaction: a partial fork is never visible.
//
// Re-grounding done per element:
//   - Agents are recreated in the target ws, bound to the target's OLDEST runtime
//     (the stable primary) or left unbound if the ws has zero runtimes. Secrets
//     (custom_env / mcp_config) reset to empty — the forker re-supplies them.
//   - Handle collisions with pre-existing target agents are resolved by suffixing
//     ("writer" → "writer-2", "-3", …).
//   - Message content is remapped from manifest @handles back to the NEW agent
//     ids (mentions[] and permission_request payload.agent_id). Mentions whose
//     handle didn't clone are dropped.
//   - Agent history is reconstructed atop SYNTHETIC terminal runs (status='done',
//     metadata.cloned_from_history=true, session_id NULL) so the daemon's claimer
//     (which filters status='pending') never touches them. A run cannot exist
//     without a runtime, so when the target ws has no runtime, agent-role messages
//     are skipped entirely (the documented 0-daemon behavior) — structure + user
//     history still clone.
//   - Cloned message timestamps are baseTime + a per-message millisecond offset so
//     created_at ordering is deterministic across all cards (time.Now() per message
//     is too coarse to guarantee tie order).
func (s *ProjectMarketplace) ForkTemplate(ctx context.Context, templateID, targetWsID, callerID uuid.UUID, versionID *uuid.UUID) (dbgen.Project, error) {
	if err := s.ws.requireRole(ctx, targetWsID, callerID, RoleOwner, RoleEditor); err != nil {
		return dbgen.Project{}, err
	}

	tpl, err := s.q.GetProjectTemplate(ctx, templateID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Project{}, ErrTemplateNotFound
		}
		return dbgen.Project{}, err
	}
	// Public, OR the caller is forking the template their own workspace owns.
	if tpl.Visibility != "public" && tpl.OwnerWorkspaceID != targetWsID {
		return dbgen.Project{}, ErrTemplateNotPublic
	}

	// Resolve the version to fork: explicit, else the template's latest.
	vid := versionID
	if vid == nil {
		vid = tpl.LatestVersionID
	}
	if vid == nil {
		return dbgen.Project{}, ErrTemplateNoVersion
	}
	ver, err := s.q.GetProjectTemplateVersion(ctx, *vid)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Project{}, ErrTemplateNoVersion
		}
		return dbgen.Project{}, err
	}
	// Object-level authz: the version MUST belong to the template the caller was
	// authorized against above. Otherwise a caller could pair a public template
	// they may fork with a version_id from a different (e.g. private) template and
	// fork that template's content. Version IDs are unguessable UUIDs, but we don't
	// rely on that — verify the link explicitly (also keeps the project_fork audit
	// row consistent).
	if ver.TemplateID != templateID {
		return dbgen.Project{}, ErrTemplateNoVersion
	}

	// Tamper check: hash the STORED bytes directly (no unmarshal+remarshal — that
	// could mask a mismatch by re-canonicalizing). The unmarshal below is only to
	// READ the manifest, and is independent of the checksum.
	if ChecksumSHA256(ver.Manifest) != ver.ChecksumSha256 {
		return dbgen.Project{}, ErrTemplateTampered
	}
	var m TemplateManifest
	if err := json.Unmarshal(ver.Manifest, &m); err != nil {
		return dbgen.Project{}, err
	}

	// Resolve the daemon binding: bind cloned agents to the target ws's OLDEST
	// runtime (ListRuntimesByWorkspace is created_at DESC, so the last element is
	// the oldest). Zero runtimes → unbound (nil).
	var boundRuntime *uuid.UUID
	if rts, err := s.q.ListRuntimesByWorkspace(ctx, targetWsID); err != nil {
		return dbgen.Project{}, err
	} else if len(rts) > 0 {
		oldest := rts[len(rts)-1].ID
		boundRuntime = &oldest
	}

	// Single transaction for the whole clone.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.Project{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	newProj, err := qtx.CreateProject(ctx, dbgen.CreateProjectParams{
		WorkspaceID: targetWsID,
		Name:        m.Project.Name,
		Description: m.Project.Description,
		CreatedBy:   callerID,
	})
	if err != nil {
		return dbgen.Project{}, err
	}

	// Free-text id rewrites for cloned message prose. The remap helpers only
	// touch structured fields, so the source project id can survive verbatim in a
	// message's content.text (e.g. a manager agent's plan that hard-codes
	// "--project <uuid>"). Rewrite source project id -> new fork's project id so
	// the cloned history is honest (defense layer A). Built once, applied per
	// cloned message below.
	replacements := map[string]string{}
	if tpl.SourceProjectID != nil {
		replacements[tpl.SourceProjectID.String()] = newProj.ID.String()
	}

	// Clone agents. Seed the used-handle set from the target ws's existing agents
	// so cloned handles never collide with what's already there.
	used := map[string]bool{}
	existing, err := s.q.ListAgentsByWorkspace(ctx, targetWsID)
	if err != nil {
		return dbgen.Project{}, err
	}
	for _, a := range existing {
		used[strings.ToLower(a.Handle)] = true
	}

	handleToNewID := map[string]uuid.UUID{} // manifest @handle -> new agent id
	for _, ma := range m.Agents {
		handle := uniqueHandle(ma.Handle, used)
		// Re-validate the cloned agent's custom_args / custom_env against the
		// same allowlist Agent.Create/Update enforce. ForkTemplate inserts via
		// qtx.CreateAgent directly, bypassing those validators, so without this
		// a tampered/legacy manifest could persist a forbidden arg
		// (--dangerously-skip-permissions) or a banned env key that the daemon
		// would later feed to the claude CLI. custom_env is reset to {} below
		// (so today only the args half is reachable), but validate both for
		// defense in depth so an unvalidated row never persists.
		if cargs, err := unmarshalArgs(ma.CustomArgs); err != nil {
			return dbgen.Project{}, fmt.Errorf("fork: agent %q custom_args: %w", ma.Handle, err)
		} else if err := validateAgentArgs(cargs); err != nil {
			return dbgen.Project{}, fmt.Errorf("fork: agent %q: %w", ma.Handle, err)
		}
		if cenv, err := unmarshalEnv(ma.customEnv); err != nil {
			return dbgen.Project{}, fmt.Errorf("fork: agent %q custom_env: %w", ma.Handle, err)
		} else if err := validateAgentEnv(cenv); err != nil {
			return dbgen.Project{}, fmt.Errorf("fork: agent %q: %w", ma.Handle, err)
		}
		newAg, err := qtx.CreateAgent(ctx, dbgen.CreateAgentParams{
			WorkspaceID:  targetWsID,
			RuntimeID:    boundRuntime,
			Handle:       handle,
			Name:         ma.Name,
			AvatarUrl:    pgtype.Text{},
			Description:  ma.Description,
			Instructions: ma.Instructions,
			Model:        strPtrToText(ma.Model),
			CustomEnv:    []byte("{}"),
			CustomArgs:   nonNilJSON(ma.CustomArgs, "[]"),
			McpConfig:    []byte("{}"),
			Skills:       nonNilJSON(ma.Skills, "[]"),
			PluginName:   pgtype.Text{},
			Commands:     nonNilJSON(ma.Commands, "[]"),
			Subagents:    nonNilJSON(ma.Subagents, "[]"),
			Hooks:        nonNilJSON(ma.Hooks, "{}"),
		})
		if err != nil {
			return dbgen.Project{}, err
		}
		handleToNewID[ma.Handle] = newAg.ID
	}

	// Clone cards + full history. globalMsgIndex drives a monotone created_at so
	// message ordering is deterministic across cards.
	baseTime := time.Now().UTC()
	globalMsgIndex := 0
	nextCreatedAt := func() time.Time {
		t := baseTime.Add(time.Duration(globalMsgIndex) * time.Millisecond)
		globalMsgIndex++
		return t
	}

	for _, mc := range m.Cards {
		newCard, err := qtx.CreateTaskCard(ctx, dbgen.CreateTaskCardParams{
			ProjectID: newProj.ID,
			Title:     mc.Title,
			Summary:   mc.Summary,
			SortOrder: mc.SortOrder,
			CreatedBy: callerID,
		})
		if err != nil {
			return dbgen.Project{}, err
		}

		// One synthetic run per source run-group, created lazily on the first
		// agent message of that group.
		runGroupToRun := map[string]uuid.UUID{}
		for _, mm := range mc.Messages {
			content := remapContentHandlesToIDs(mm.Content, handleToNewID)
			content = sanitizeClonedText(content, replacements)
			switch mm.Role {
			case "user":
				if _, err := qtx.InsertClonedUserMessage(ctx, dbgen.InsertClonedUserMessageParams{
					TaskCardID:   newCard.ID,
					AuthorUserID: &callerID,
					Content:      content,
					Metadata:     []byte("{}"),
					CreatedAt:    nextCreatedAt(),
				}); err != nil {
					return dbgen.Project{}, err
				}
			case "system":
				if _, err := qtx.InsertClonedSystemMessage(ctx, dbgen.InsertClonedSystemMessageParams{
					TaskCardID: newCard.ID,
					Content:    content,
					Metadata:   []byte("{}"),
					CreatedAt:  nextCreatedAt(),
				}); err != nil {
					return dbgen.Project{}, err
				}
			case "agent":
				// Resolve the authoring NEW agent from the manifest's recorded
				// handle. If unresolved (handle empty, or didn't clone) we cannot
				// attribute the message — skip it rather than misattribute.
				agentID, ok := handleToNewID[mm.AgentHandle]
				if !ok {
					continue
				}
				// An agent message needs a backing run row, which requires a
				// runtime. With no runtime bound, drop agent history entirely.
				if boundRuntime == nil {
					continue
				}
				// Defense against a malformed/hostile manifest: an agent message
				// MUST carry a run_group and a seq, else the message CHECK
				// (role='agent' requires task_run_id AND seq non-null) and the
				// UNIQUE(task_run_id, seq) index would abort the whole fork tx.
				// An honest manifest always has both (real agent messages always
				// have a run + seq). Skip the message rather than brick the fork.
				if mm.RunGroup == "" || mm.Seq == nil {
					continue
				}
				runID, ok := runGroupToRun[mm.RunGroup]
				if !ok {
					run, err := qtx.InsertHistoricalRun(ctx, dbgen.InsertHistoricalRunParams{
						WorkspaceID:   targetWsID,
						TaskCardID:    newCard.ID,
						AgentID:       agentID,
						RuntimeID:     *boundRuntime,
						AgentSnapshot: []byte("{}"),
					})
					if err != nil {
						return dbgen.Project{}, err
					}
					runID = run.ID
					runGroupToRun[mm.RunGroup] = runID
				}
				// Guaranteed non-nil by the guard above.
				seq := pgtype.Int4{Int32: int32(*mm.Seq), Valid: true}
				rid := runID
				aid := agentID
				if _, err := qtx.InsertClonedAgentMessage(ctx, dbgen.InsertClonedAgentMessageParams{
					TaskCardID:    newCard.ID,
					AuthorAgentID: &aid,
					Content:       content,
					TaskRunID:     &rid,
					Seq:           seq,
					Metadata:      []byte("{}"),
					CreatedAt:     nextCreatedAt(),
				}); err != nil {
					return dbgen.Project{}, err
				}
			default:
				// Unknown role: clone as a system message so no history is lost.
				if _, err := qtx.InsertClonedSystemMessage(ctx, dbgen.InsertClonedSystemMessageParams{
					TaskCardID: newCard.ID,
					Content:    content,
					Metadata:   []byte("{}"),
					CreatedAt:  nextCreatedAt(),
				}); err != nil {
					return dbgen.Project{}, err
				}
			}
		}
	}

	if _, err := qtx.CreateProjectFork(ctx, dbgen.CreateProjectForkParams{
		TargetWorkspaceID: targetWsID,
		TargetProjectID:   newProj.ID,
		SourceTemplateID:  &templateID,
		SourceVersionID:   vid,
		ForkedBy:          callerID,
	}); err != nil {
		return dbgen.Project{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return dbgen.Project{}, err
	}

	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type:    ProjectForked,
			Scope:   realtime.ScopeWorkspace,
			ID:      targetWsID,
			Payload: map[string]any{"project_id": newProj.ID},
		})
	}

	return newProj, nil
}

// uniqueHandle returns base if its lower-cased form is free in used, else
// base+"-2", base+"-3", … until one is free. It marks the chosen handle used so
// repeated calls within one fork never collide with each other either.
func uniqueHandle(base string, used map[string]bool) string {
	if !used[strings.ToLower(base)] {
		used[strings.ToLower(base)] = true
		return base
	}
	for i := 2; ; i++ {
		cand := base + "-" + strconv.Itoa(i)
		if !used[strings.ToLower(cand)] {
			used[strings.ToLower(cand)] = true
			return cand
		}
	}
}

// nonNilJSON normalizes a manifest JSONB field to insertable bytes: an empty or
// JSON-null value becomes the given fallback ("[]" for arrays, "{}" for objects)
// so the agent columns are always valid, non-null JSONB.
func nonNilJSON(b json.RawMessage, fallback string) []byte {
	if len(b) == 0 || string(b) == "null" {
		return []byte(fallback)
	}
	return []byte(b)
}

// unmarshalArgs decodes a manifest custom_args JSONB ([]string, possibly
// null/empty) so ForkTemplate can re-run validateAgentArgs on it before the
// cloned row is persisted. Empty/null → nil slice (validates trivially).
func unmarshalArgs(b json.RawMessage) ([]string, error) {
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var args []string
	if err := json.Unmarshal(b, &args); err != nil {
		return nil, err
	}
	return args, nil
}

// unmarshalEnv decodes a manifest custom_env JSONB (map[string]string,
// possibly null/empty) so ForkTemplate can re-run validateAgentEnv on it.
// Empty/null → nil map (validates trivially).
func unmarshalEnv(b json.RawMessage) (map[string]string, error) {
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var env map[string]string
	if err := json.Unmarshal(b, &env); err != nil {
		return nil, err
	}
	return env, nil
}

// strPtrToText converts a manifest *string model into the pgtype.Text the agent
// column expects (nil → NULL).
func strPtrToText(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}

// remapContentHandlesToIDs is the INVERSE of remapContentIDsToHandles: it
// rewrites a manifest message's portable @handles back to the NEW per-instance
// agent ids so the cloned content is live again.
//   - content.mentions[]: each handle -> handleToID[handle].String(); handles not
//     in the map (an agent that didn't clone) are DROPPED.
//   - content.payload.agent_id: handle -> id string; left verbatim if unresolved
//     (preserves the permission_request shape — mirrors the freeze-side edge case
//     for an archived agent).
//
// approval_id was already stripped at freeze, so there's nothing to re-ground
// there. Content that isn't a JSON object is returned unchanged.
func remapContentHandlesToIDs(content []byte, handleToID map[string]uuid.UUID) json.RawMessage {
	var obj map[string]any
	if err := json.Unmarshal(content, &obj); err != nil {
		return json.RawMessage(content)
	}

	if rawMentions, ok := obj["mentions"].([]any); ok {
		remapped := make([]any, 0, len(rawMentions))
		for _, v := range rawMentions {
			handle, ok := v.(string)
			if !ok {
				continue
			}
			if id, ok := handleToID[handle]; ok {
				remapped = append(remapped, id.String())
			}
			// handle not in the map (agent didn't clone) → drop the mention.
		}
		obj["mentions"] = remapped
	}

	if payload, ok := obj["payload"].(map[string]any); ok {
		if rawHandle, ok := payload["agent_id"].(string); ok {
			if id, ok := handleToID[rawHandle]; ok {
				payload["agent_id"] = id.String()
			}
			// Unresolved handle is left verbatim rather than dropped: removing it
			// would corrupt the permission_request shape.
		}
		obj["payload"] = payload
	}

	out, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(content)
	}
	return json.RawMessage(out)
}

// sanitizeClonedText rewrites stale source-instance ids that survive verbatim
// inside a cloned message's content.text. The remap helpers only touch the
// structured mentions[]/payload fields, so a source project id written into a
// message's prose (e.g. a manager agent's plan that hard-codes
// "--project <uuid>") would otherwise clone unchanged and mislead the forked
// agent. Replaces each key in `replacements` with its value inside the decoded
// "text" field only. Best-effort: content that is not a JSON object, or has no
// string "text", is returned unchanged.
func sanitizeClonedText(content []byte, replacements map[string]string) json.RawMessage {
	if len(replacements) == 0 {
		return json.RawMessage(content)
	}
	var obj map[string]any
	if err := json.Unmarshal(content, &obj); err != nil {
		return json.RawMessage(content)
	}
	txt, ok := obj["text"].(string)
	if !ok {
		return json.RawMessage(content)
	}
	for from, to := range replacements {
		txt = strings.ReplaceAll(txt, from, to)
	}
	obj["text"] = txt
	out, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(content)
	}
	return json.RawMessage(out)
}
