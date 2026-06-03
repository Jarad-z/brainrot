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
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// ErrRunNotForRuntime is returned by the daemon write-path service methods
// when the URL-supplied run_id is not owned by the authenticated runtime.
// Handlers map this to 404 (rather than 403) so an attacker cannot use the
// status code as a run-id existence oracle. See SEC-1.
var ErrRunNotForRuntime = errors.New("run: not owned by this runtime")

type Run struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
}

func NewRun(pool *pgxpool.Pool, q *dbgen.Queries) *Run {
	return &Run{pool: pool, q: q}
}

func (s *Run) WithBus(b *events.Bus) *Run { s.bus = b; return s }

func (s *Run) ListByCard(ctx context.Context, cardID uuid.UUID) ([]dbgen.AgentTaskQueue, error) {
	return s.q.ListRunsByCard(ctx, cardID)
}

// AppendAgentMessage inserts an agent-role message for this run with (run_id, seq)
// idempotency. If the run is still pending/claimed it is moved to running.
//
// runtimeID is the authenticated caller (middleware.RuntimeFromCtx). The run is
// looked up scoped to that runtime so a runtime cannot forge messages on a run
// it does not own; on mismatch we return ErrRunNotForRuntime before any write.
func (s *Run) AppendAgentMessage(ctx context.Context, runtimeID, runID uuid.UUID, seq int32, content map[string]any) (uuid.UUID, error) {
	run, err := s.q.GetRunForRuntime(ctx, dbgen.GetRunForRuntimeParams{ID: runID, RuntimeID: runtimeID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrRunNotForRuntime
		}
		return uuid.Nil, err
	}
	if run.Status == "pending" || run.Status == "claimed" {
		_ = s.q.SetRunRunning(ctx, runID)
	}
	cb, _ := json.Marshal(content)
	authorAgentID := run.AgentID
	runIDPtr := runID
	msg, err := s.q.InsertAgentMessage(ctx, dbgen.InsertAgentMessageParams{
		TaskCardID:    run.TaskCardID,
		AuthorAgentID: &authorAgentID,
		Content:       cb,
		TaskRunID:     &runIDPtr,
		Seq:           pgtype.Int4{Int32: seq, Valid: true},
	})
	if err != nil {
		return uuid.Nil, err
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.MessageAppended, Scope: "task", ID: run.TaskCardID,
			Payload: map[string]any{"message_id": msg.ID, "seq": seq, "content": content},
		})
	}
	return msg.ID, nil
}

// Complete marks the run finished with the given terminal status.
// If the run is already in a terminal state (canceled, done, failed) this is a
// no-op: a daemon's late "done" report must not resurrect a run that was
// already canceled by the user.
//
// runtimeID is the authenticated caller (middleware.RuntimeFromCtx). The run is
// looked up scoped to that runtime so a runtime cannot mark a run it does not
// own done/failed/canceled (and thereby fire promoteQueued / RunCompleted /
// the auto cross-card callback); on mismatch we return ErrRunNotForRuntime
// before any mutation or side effect.
func (s *Run) Complete(ctx context.Context, runtimeID, runID uuid.UUID, status, errStr, sessionID string) error {
	if status != "done" && status != "failed" && status != "canceled" {
		return errors.New("invalid status")
	}
	run, err := s.q.GetRunForRuntime(ctx, dbgen.GetRunForRuntimeParams{ID: runID, RuntimeID: runtimeID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRunNotForRuntime
		}
		return err
	}
	// Fast-path guard: never overwrite a terminal status. This can happen when
	// the user cancels a run (setting DB status to "canceled") while the daemon
	// is still executing; the daemon's subsequent Complete call would otherwise
	// flip the status back to "done". This in-Go check is only an optimization —
	// it reads run.Status from the GetRun above, which can be stale if a cancel
	// commits between that read and FinishRun below. The real correctness barrier
	// is FinishRun's conditional WHERE clause (CB-3); we bail on zero rows
	// affected so no side effect fires on a no-op completion.
	if run.Status == "canceled" || run.Status == "done" || run.Status == "failed" {
		return nil
	}
	errText := pgtype.Text{}
	if errStr != "" {
		errText = pgtype.Text{String: errStr, Valid: true}
	}
	// session_id is set authoritatively at enqueue time and we pass it to claude
	// via --session-id. The daemon-reported sessionID arg is ignored here:
	// stream-json's first-line session_id field is not the same as the jsonl
	// filename and trusting it caused the "No conversation found" resume bug.
	// FinishRun's COALESCE leaves the existing column untouched on NULL.
	_ = sessionID
	affected, err := s.q.FinishRun(ctx, dbgen.FinishRunParams{
		ID: runID, Status: status, Error: errText, SessionID: pgtype.Text{},
	})
	if err != nil {
		return err
	}
	// CB-3: the row was already terminal (e.g. a concurrent user cancel committed
	// after our GetRun read). The conditional UPDATE no-opped, so this completion
	// must not fire promoteQueued, the RunCompleted event, or the auto-callback —
	// the cancel stands.
	if affected == 0 {
		return nil
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.RunCompleted, Scope: "task", ID: run.TaskCardID,
			Payload: map[string]any{"run_id": runID, "status": status, "error": errStr},
		})
	}
	if status == "done" {
		s.promoteQueued(ctx, run)
	}
	// Auto-callback: a normal sub-card flagged auto_callback fires a cross-card
	// callback to the project's main card on any terminal status.
	if card, err := s.q.GetTaskCard(ctx, run.TaskCardID); err == nil && card.AutoCallback && card.Kind == "normal" {
		// CB-4: depth is seeded to 0 and never re-derived from an inbound
		// callback_depth header, so the maxCallbackDepth guard in
		// triggerCrossCardCallback is presently unreachable (dead loop protection).
		// See the maxCallbackDepth doc in callback.go.
		s.triggerCrossCardCallback(ctx, run, status, 0)
	}
	return nil
}

func (s *Run) promoteQueued(ctx context.Context, run dbgen.AgentTaskQueue) {
	msg, err := s.q.NextQueuedMessage(ctx, run.TaskCardID)
	if err != nil {
		return
	}

	var c struct {
		Mentions []string `json:"mentions"`
	}
	_ = json.Unmarshal(msg.Content, &c)
	var m struct {
		PromotedAgents []string `json:"promoted_agents"`
	}
	_ = json.Unmarshal(msg.Metadata, &m)

	promotedSet := map[string]bool{}
	for _, a := range m.PromotedAgents {
		promotedSet[a] = true
	}

	targets := c.Mentions
	if len(targets) == 0 {
		// fallback for messages written before mentions were persisted
		targets = []string{run.AgentID.String()}
		promotedSet = map[string]bool{}
	}

	var pickedID uuid.UUID
	var pickedAgent dbgen.Agent
	found := false
	for _, raw := range targets {
		if promotedSet[raw] {
			continue
		}
		agID, err := uuid.Parse(raw)
		if err != nil {
			continue
		}
		ag, err := s.q.GetAgent(ctx, agID)
		if err != nil {
			continue
		}
		if ag.WorkspaceID != run.WorkspaceID {
			continue
		}
		// Unbound agent (runtime_id IS NULL) has no daemon to run it — it can
		// never be claimed off the queue, so don't pick it for promotion.
		if ag.RuntimeID == nil {
			continue
		}
		pickedID, pickedAgent, found = agID, ag, true
		break
	}

	if !found {
		_ = s.q.ClearMessageQueued(ctx, msg.ID)
		return
	}

	snap, _ := marshalAgentSnapshot(pickedAgent)
	triggerID := msg.ID
	_, err = s.q.EnqueueTask(ctx, dbgen.EnqueueTaskParams{
		WorkspaceID: run.WorkspaceID,
		TaskCardID:  run.TaskCardID,
		AgentID:     pickedID,
		// Safe to deref: the selection loop above only sets found=true when
		// pickedAgent.RuntimeID != nil (unbound agents are skipped).
		RuntimeID:        *pickedAgent.RuntimeID,
		TriggerMessageID: &triggerID,
		AgentSnapshot:    snap,
		SessionID:        resumeSession(ctx, s.q, run.TaskCardID, pickedID),
	})
	if err != nil {
		return
	}

	_ = s.q.AppendPromotedAgent(ctx, dbgen.AppendPromotedAgentParams{
		ID:      msg.ID,
		AgentID: pickedID.String(),
	})

	promotedSet[pickedID.String()] = true
	remaining := false
	for _, raw := range c.Mentions {
		if !promotedSet[raw] {
			remaining = true
			break
		}
	}
	if !remaining {
		_ = s.q.ClearMessageQueued(ctx, msg.ID)
	}
}
