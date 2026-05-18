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
func (s *Run) AppendAgentMessage(ctx context.Context, runID uuid.UUID, seq int32, content map[string]any) (uuid.UUID, error) {
	run, err := s.q.GetRun(ctx, runID)
	if err != nil {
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
func (s *Run) Complete(ctx context.Context, runID uuid.UUID, status, errStr, sessionID string) error {
	if status != "done" && status != "failed" && status != "canceled" {
		return errors.New("invalid status")
	}
	run, err := s.q.GetRun(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	// Guard: never overwrite a terminal status. This can happen when the
	// user cancels a run (setting DB status to "canceled") while the daemon
	// is still executing; the daemon's subsequent Complete call would
	// otherwise flip the status back to "done".
	if run.Status == "canceled" || run.Status == "done" || run.Status == "failed" {
		return nil
	}
	errText := pgtype.Text{}
	if errStr != "" {
		errText = pgtype.Text{String: errStr, Valid: true}
	}
	sessText := pgtype.Text{}
	if sessionID != "" {
		sessText = pgtype.Text{String: sessionID, Valid: true}
	}
	if err := s.q.FinishRun(ctx, dbgen.FinishRunParams{
		ID: runID, Status: status, Error: errText, SessionID: sessText,
	}); err != nil {
		return err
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
	return nil
}

func (s *Run) promoteQueued(ctx context.Context, run dbgen.AgentTaskQueue) {
	msg, err := s.q.NextQueuedMessage(ctx, run.TaskCardID)
	if err != nil {
		return
	}
	triggerID := msg.ID
	_, err = s.q.EnqueueTask(ctx, dbgen.EnqueueTaskParams{
		WorkspaceID:      run.WorkspaceID,
		TaskCardID:       run.TaskCardID,
		AgentID:          run.AgentID,
		RuntimeID:        run.RuntimeID,
		TriggerMessageID: &triggerID,
		AgentSnapshot:    run.AgentSnapshot,
		SessionID:        run.SessionID,
	})
	if err == nil {
		_ = s.q.ClearMessageQueued(ctx, msg.ID)
	}
}
