package service

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrApprovalAlreadyPending = errors.New("approval: already pending for run")
	ErrApprovalNotPending     = errors.New("approval: not pending or unknown")
)

type Approval struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
	not  *daemonws.Notifier
}

func NewApproval(pool *pgxpool.Pool, q *dbgen.Queries) *Approval {
	return &Approval{pool: pool, q: q}
}

func (a *Approval) WithBus(b *events.Bus) *Approval         { a.bus = b; return a }
func (a *Approval) WithNotifier(n *daemonws.Notifier) *Approval { a.not = n; return a }

func (a *Approval) ListByCard(ctx context.Context, cardID uuid.UUID) ([]dbgen.ApprovalRequest, error) {
	return a.q.ListApprovalsByCard(ctx, cardID)
}

// Request creates an approval_request and sets the run to awaiting_approval.
func (a *Approval) Request(ctx context.Context, runIDStr string, toolName string, input map[string]any, ttl time.Duration) (dbgen.ApprovalRequest, error) {
	runID, err := uuid.Parse(runIDStr)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	run, err := a.q.GetRun(ctx, runID)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	inJSON, _ := json.Marshal(input)
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	defer tx.Rollback(ctx)
	qtx := a.q.WithTx(tx)

	row, err := qtx.CreateApproval(ctx, dbgen.CreateApprovalParams{
		RunID: runID, TaskCardID: run.TaskCardID,
		ToolName: toolName, ToolInput: inJSON,
		ExpiresAt: time.Now().Add(ttl),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.ApprovalRequest{}, ErrApprovalAlreadyPending
		}
		return dbgen.ApprovalRequest{}, err
	}
	if err := qtx.SetRunAwaitingApproval(ctx, runID); err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	if a.bus != nil {
		a.bus.Publish(events.Event{
			Type: events.ApprovalRequested, Scope: "task", ID: run.TaskCardID,
			Payload: map[string]any{
				"approval_id": row.ID,
				"run_id":      runID,
				"tool_name":   toolName,
				"tool_input":  input,
				"expires_at":  row.ExpiresAt,
			},
		})
	}
	return row, nil
}

// Decide records the decision and notifies the daemon.
func (a *Approval) Decide(ctx context.Context, approvalID, decider uuid.UUID, decision, note string) (dbgen.ApprovalRequest, error) {
	if decision != "approved" && decision != "denied" {
		return dbgen.ApprovalRequest{}, ErrInvalidArg
	}
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	defer tx.Rollback(ctx)
	qtx := a.q.WithTx(tx)

	deciderPtr := decider
	noteText := pgtype.Text{}
	if note != "" {
		noteText = pgtype.Text{String: note, Valid: true}
	}
	row, err := qtx.DecideApproval(ctx, dbgen.DecideApprovalParams{
		ID: approvalID, Status: decision,
		DecidedBy:    &deciderPtr,
		DecisionNote: noteText,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.ApprovalRequest{}, ErrApprovalNotPending
		}
		return dbgen.ApprovalRequest{}, err
	}
	if err := qtx.SetRunRunningFromApproval(ctx, row.RunID); err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return dbgen.ApprovalRequest{}, err
	}

	if a.bus != nil {
		a.bus.Publish(events.Event{
			Type: events.ApprovalDecided, Scope: "task", ID: row.TaskCardID,
			Payload: map[string]any{
				"approval_id": approvalID, "decision": decision, "note": note,
			},
		})
	}
	if a.not != nil {
		run, _ := a.q.GetRun(ctx, row.RunID)
		a.not.ApprovalDecided(run.RuntimeID, row.RunID, approvalID, decision, note)
	}
	return row, nil
}

// TimeoutExpired marks pending approvals expired; used by sweeper.
func (a *Approval) TimeoutExpired(ctx context.Context) ([]dbgen.TimeoutExpiredApprovalsRow, error) {
	rows, err := a.q.TimeoutExpiredApprovals(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		_ = a.q.FinishRun(ctx, dbgen.FinishRunParams{
			ID: r.RunID, Status: "failed",
			Error: pgtype.Text{String: "approval_timeout", Valid: true},
		})
		if a.bus != nil {
			run, _ := a.q.GetRun(ctx, r.RunID)
			a.bus.Publish(events.Event{
				Type: events.RunCompleted, Scope: "task", ID: run.TaskCardID,
				Payload: map[string]any{"run_id": r.RunID, "status": "failed", "error": "approval_timeout"},
			})
			if a.not != nil {
				a.not.ApprovalDecided(run.RuntimeID, r.RunID, r.ID, "timeout", "")
			}
		}
	}
	return rows, nil
}
