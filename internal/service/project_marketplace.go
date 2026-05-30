package service

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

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

		// First pass: discover every mentioned agent id and resolve it to a
		// handle (+ append a ManifestAgent). On GetAgent error (archived or
		// deleted) we skip the id; pass 2 then drops that dangling mention.
		for _, msg := range msgs {
			for _, agID := range mentionedAgentIDs(msg) {
				key := agID.String()
				if _, ok := agentIDToHandle[key]; ok {
					continue
				}
				ag, err := s.q.GetAgent(ctx, agID)
				if err != nil {
					continue // unresolved → mention dropped in pass 2
				}
				agentIDToHandle[key] = ag.Handle
				if !addedAgent[key] {
					addedAgent[key] = true
					m.Agents = append(m.Agents, manifestAgentFrom(ag))
				}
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
