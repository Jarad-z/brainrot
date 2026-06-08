package service

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/runscope"
	"github.com/zhangtema/brainrot/internal/wire"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// ErrAgentUnbound is returned when a dispatch is attempted against an agent
// that has no runtime (runtime_id IS NULL). An unbound agent — e.g. a freshly
// forked template agent that hasn't been claimed by a daemon — must never be
// enqueued: it has no daemon to run it, so it can never be claimed.
var ErrAgentUnbound = errors.New("message: agent is not bound to a daemon")

type Message struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	ws   *Workspace
	ag   *Agent
	bus  *events.Bus
}

func NewMessage(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace, ag *Agent) *Message {
	return &Message{pool: pool, q: q, ws: ws, ag: ag}
}

func (s *Message) WithBus(bus *events.Bus) *Message { s.bus = bus; return s }

func (s *Message) ListByCard(ctx context.Context, caller, cardID uuid.UUID) ([]dbgen.Message, error) {
	card, err := s.q.GetTaskCard(ctx, cardID)
	if err != nil {
		return nil, err
	}
	p, err := s.q.GetProject(ctx, card.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	return s.q.ListMessagesByCard(ctx, cardID)
}

type EnqueuedRun struct {
	RunID     uuid.UUID
	AgentID   uuid.UUID
	RuntimeID uuid.UUID
}

// AppendUser inserts a user message and, for each mentioned agent, tries to
// enqueue a run. The DB has a partial unique index that allows at most one
// active row (status in pending/claimed/running/awaiting_approval) per
// task_card_id — so a second @mention while the first is still active does
// NOT enqueue. We mark the message metadata.queued=true in that case so the
// UI can show "queued behind active run" without polling.
//
// Returns the inserted message and the list of newly-enqueued runs (may be
// empty if all mentions hit the partial-unique-index serialization).
func (s *Message) AppendUser(ctx context.Context, caller, cardID uuid.UUID, text string, mentionedAgentIDs []string) (dbgen.Message, []EnqueuedRun, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return dbgen.Message{}, nil, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	card, err := qtx.GetTaskCard(ctx, cardID)
	if err != nil {
		return dbgen.Message{}, nil, err
	}
	// A per-run agent PAT is confined to its run's project. Reject any attempt
	// to post / dispatch onto a card in a DIFFERENT project up front — before
	// RBAC — so a forked project's manager can't dispatch a run back onto a
	// source-project card via a stale sibling-card UUID. Human sessions /
	// unscoped PATs return ok==false and skip this check.
	if rp, ok := runscope.Project(ctx); ok && rp != card.ProjectID {
		return dbgen.Message{}, nil, ErrProjectScopeViolation
	}
	proj, err := qtx.GetProject(ctx, card.ProjectID)
	if err != nil {
		return dbgen.Message{}, nil, err
	}
	if err := s.ws.requireRole(ctx, proj.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Message{}, nil, err
	}

	// Validate mentions up front so we can persist the canonical list in content.
	// Allowed set = own workspace agents + installed marketplace agents (via
	// ListAvailableAgents). For installed agents, Agent.RuntimeID points at the
	// publisher's runtime, so EnqueueTask below routes correctly cross-workspace.
	//
	// Read happens outside the tx (a.q, not qtx) — agent metadata only, no
	// consistency issue with the message insert. Same pattern as
	// friend.go::AcceptRequest reading relationship status before opening tx.
	// Caller is already verified as RoleOwner/Editor of proj.WorkspaceID above,
	// which satisfies ListAvailableAgents' ws-member RBAC check.
	available, err := s.ag.ListAvailableAgents(ctx, proj.WorkspaceID, caller)
	if err != nil {
		return dbgen.Message{}, nil, err
	}
	allowedByID := make(map[uuid.UUID]dbgen.Agent, len(available))
	for _, r := range available {
		allowedByID[r.Agent.ID] = r.Agent
	}

	type validated struct {
		id    uuid.UUID
		agent dbgen.Agent
	}
	var vlist []validated
	var validatedIDs []string
	for _, raw := range mentionedAgentIDs {
		agID, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		ag, ok := allowedByID[agID]
		if !ok {
			continue // not own, not installed in this ws → reject
		}
		vlist = append(vlist, validated{id: agID, agent: ag})
		validatedIDs = append(validatedIDs, agID.String())
	}

	contentMap := map[string]any{"text": text}
	if len(validatedIDs) > 0 {
		contentMap["mentions"] = validatedIDs
	}
	contentJSON, _ := json.Marshal(contentMap)
	metaJSON, _ := json.Marshal(map[string]any{})
	callerCopy := caller
	msg, err := qtx.InsertUserMessage(ctx, dbgen.InsertUserMessageParams{
		TaskCardID:   cardID,
		AuthorUserID: &callerCopy,
		Content:      contentJSON,
		Metadata:     metaJSON,
	})
	if err != nil {
		return dbgen.Message{}, nil, err
	}

	var runs []EnqueuedRun
	queuedBehindActive := false
	msgIDCopy := msg.ID
	for _, v := range vlist {
		// Dispatch guard: an unbound agent (runtime_id IS NULL) has no daemon
		// to run it. Reject the whole enqueue rather than write a queue row that
		// can never be claimed (AgentTaskQueue.RuntimeID is NOT NULL).
		//
		// This deliberately ABORTS the append (rolls back the message insert),
		// unlike the "queued behind active run" path below which continues with
		// partial success. The difference is intentional: queueing is a transient
		// state that resolves itself when the active run finishes, but an unbound
		// mention is a permanent caller error — silently posting the message with
		// no run would make `@unbound-agent` look like it worked. Don't soften
		// this to a `continue`.
		if v.agent.RuntimeID == nil {
			return dbgen.Message{}, nil, ErrAgentUnbound
		}
		snap, _ := marshalAgentSnapshot(v.agent)
		row, err := qtx.EnqueueTask(ctx, dbgen.EnqueueTaskParams{
			WorkspaceID:      proj.WorkspaceID,
			TaskCardID:       cardID,
			AgentID:          v.id,
			RuntimeID:        *v.agent.RuntimeID,
			TriggerMessageID: &msgIDCopy,
			AgentSnapshot:    snap,
			SessionID:        resumeSession(ctx, qtx, cardID, v.id),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				queuedBehindActive = true
				continue
			}
			return dbgen.Message{}, nil, err
		}
		runs = append(runs, EnqueuedRun{RunID: row.ID, AgentID: v.id, RuntimeID: *v.agent.RuntimeID})
		if err := qtx.AppendPromotedAgent(ctx, dbgen.AppendPromotedAgentParams{
			ID:      msg.ID,
			AgentID: v.id.String(),
		}); err != nil {
			return dbgen.Message{}, nil, err
		}
	}

	if queuedBehindActive {
		if err := qtx.MarkMessageQueued(ctx, msg.ID); err != nil {
			return dbgen.Message{}, nil, err
		}
		// reflect queued=true in returned struct so caller doesn't need a re-select
		msg.Metadata, _ = json.Marshal(map[string]any{"queued": true})
	}

	if err := tx.Commit(ctx); err != nil {
		return dbgen.Message{}, nil, err
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.MessageAppended, Scope: "task", ID: cardID,
			Payload: map[string]any{"message": wire.ToMessageView(msg), "runs": runs},
		})
	}
	return msg, runs, nil
}

// resumeSession returns the session_id that the next enqueue for (card, agent)
// should carry. If a prior run on this (card, agent) already has one, reuse it
// so the daemon can --resume the same claude jsonl. Otherwise mint a fresh
// UUID up front: the daemon will pass it as --session-id to claude, which
// makes the resulting jsonl filename equal to this UUID and lets subsequent
// runs resume deterministically. We never trust daemon-reported session ids
// (stream-json's session_id field is undocumented and not the jsonl filename).
func resumeSession(ctx context.Context, q *dbgen.Queries, cardID, agentID uuid.UUID) pgtype.Text {
	rows, err := q.ListRunsByCard(ctx, cardID)
	if err == nil {
		for _, r := range rows {
			if r.AgentID == agentID && r.SessionID.Valid && r.SessionID.String != "" {
				return r.SessionID
			}
		}
	}
	return pgtype.Text{String: uuid.NewString(), Valid: true}
}
