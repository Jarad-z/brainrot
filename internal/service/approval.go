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
	ws   *Workspace // optional; when set, Decide enforces ws membership
}

func NewApproval(pool *pgxpool.Pool, q *dbgen.Queries) *Approval {
	return &Approval{pool: pool, q: q}
}

func (a *Approval) WithBus(b *events.Bus) *Approval             { a.bus = b; return a }
func (a *Approval) WithNotifier(n *daemonws.Notifier) *Approval { a.not = n; return a }
func (a *Approval) WithWorkspace(ws *Workspace) *Approval       { a.ws = ws; return a }

func (a *Approval) ListByCard(ctx context.Context, cardID uuid.UUID) ([]dbgen.ApprovalRequest, error) {
	return a.q.ListApprovalsByCard(ctx, cardID)
}

// Request creates an approval_request, inserts a synthetic
// `permission_request` agent message into the chat stream (so reloads can
// re-render the approval card from history), sets the run to
// awaiting_approval, and publishes the WS event. Agent handle is included
// in both the message payload and the WS event so hub views don't N+1.
//
// runtimeID is the authenticated caller (middleware.RuntimeFromCtx). The run is
// looked up scoped to that runtime so a runtime cannot create approval requests
// on a run it does not own; on mismatch we return ErrRunNotForRuntime before any
// row is written.
func (a *Approval) Request(ctx context.Context, runtimeID uuid.UUID, runIDStr string, toolName string, input map[string]any, ttl time.Duration) (dbgen.ApprovalRequest, error) {
	runID, err := uuid.Parse(runIDStr)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	run, err := a.q.GetRunForRuntime(ctx, dbgen.GetRunForRuntimeParams{ID: runID, RuntimeID: runtimeID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.ApprovalRequest{}, ErrRunNotForRuntime
		}
		return dbgen.ApprovalRequest{}, err
	}
	ag, err := a.q.GetAgent(ctx, run.AgentID)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	inJSON, _ := json.Marshal(input)
	expiresAt := time.Now().Add(ttl)

	tx, err := a.pool.Begin(ctx)
	if err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	defer tx.Rollback(ctx)
	qtx := a.q.WithTx(tx)

	row, err := qtx.CreateApproval(ctx, dbgen.CreateApprovalParams{
		RunID: runID, TaskCardID: run.TaskCardID,
		ToolName: toolName, ToolInput: inJSON,
		ExpiresAt: expiresAt,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.ApprovalRequest{}, ErrApprovalAlreadyPending
		}
		return dbgen.ApprovalRequest{}, err
	}

	// Compute next seq within the run and insert the synthetic message in
	// the same tx so reloads see the approval card in the chat stream.
	var nextSeq int32
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM message WHERE task_run_id = $1`,
		runID,
	).Scan(&nextSeq); err != nil {
		return dbgen.ApprovalRequest{}, err
	}
	msgPayload := map[string]any{
		"approval_id":  row.ID,
		"tool_name":    toolName,
		"tool_input":   input,
		"expires_at":   expiresAt,
		"agent_id":     run.AgentID,
		"agent_handle": ag.Handle,
	}
	msgContent, _ := json.Marshal(map[string]any{
		"type":    "permission_request",
		"payload": msgPayload,
	})
	authorAgentID := run.AgentID
	runIDCopy := runID
	if _, err := qtx.InsertAgentMessage(ctx, dbgen.InsertAgentMessageParams{
		TaskCardID:    run.TaskCardID,
		AuthorAgentID: &authorAgentID,
		Content:       msgContent,
		TaskRunID:     &runIDCopy,
		Seq:           pgtype.Int4{Int32: nextSeq, Valid: true},
	}); err != nil {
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
				"approval_id":  row.ID,
				"run_id":       runID,
				"tool_name":    toolName,
				"tool_input":   input,
				"expires_at":   row.ExpiresAt,
				"agent_id":     run.AgentID,
				"agent_handle": ag.Handle,
			},
		})
	}
	return row, nil
}

// Decide records the decision and notifies the daemon.
func (a *Approval) Decide(ctx context.Context, approvalID, decider uuid.UUID, decision, note string) (dbgen.ApprovalRequest, error) {
	switch decision {
	case "approved", "denied", "approved_with_edits":
	default:
		return dbgen.ApprovalRequest{}, ErrInvalidArg
	}
	// Resolve approval → task → project → workspace and require decider is at
	// least an editor in that workspace. We read uncommitted state outside the
	// tx because RBAC is idempotent and a stale read here is harmless (the
	// inner UPDATE-WHERE-status='pending' is still the authoritative gate).
	if a.ws != nil {
		ap, err := a.q.GetApproval(ctx, approvalID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return dbgen.ApprovalRequest{}, ErrApprovalNotPending
			}
			return dbgen.ApprovalRequest{}, err
		}
		card, err := a.q.GetTaskCard(ctx, ap.TaskCardID)
		if err != nil {
			return dbgen.ApprovalRequest{}, err
		}
		proj, err := a.q.GetProject(ctx, card.ProjectID)
		if err != nil {
			return dbgen.ApprovalRequest{}, err
		}
		if err := a.ws.requireRole(ctx, proj.WorkspaceID, decider, RoleOwner, RoleEditor); err != nil {
			return dbgen.ApprovalRequest{}, err
		}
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
		// FinishRun is now conditional (CB-3): it no-ops if the run already
		// reached a terminal status, so a timeout cannot clobber a done/canceled
		// run. Best-effort sweep — rows-affected is not actioned here.
		_, _ = a.q.FinishRun(ctx, dbgen.FinishRunParams{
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
