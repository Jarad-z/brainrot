package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Task struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	proj *Project
	ws   *Workspace
	bus  *events.Bus
}

func NewTask(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace, proj *Project) *Task {
	return &Task{pool: pool, q: q, ws: ws, proj: proj}
}

// WithBus enables event publishing on this service.
// Returns the receiver for fluent wiring.
func (s *Task) WithBus(bus *events.Bus) *Task { s.bus = bus; return s }

func (s *Task) Create(ctx context.Context, caller, projectID uuid.UUID, title, summary string, sortOrder float64) (dbgen.TaskCard, error) {
	p, err := s.proj.Get(ctx, caller, projectID)
	if err != nil {
		return dbgen.TaskCard{}, err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.TaskCard{}, err
	}
	row, err := s.q.CreateTaskCard(ctx, dbgen.CreateTaskCardParams{
		ProjectID: projectID, Title: title, Summary: summary, SortOrder: sortOrder, CreatedBy: caller,
	})
	if err != nil {
		return row, err
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.TaskCreated, Scope: "project", ID: row.ProjectID,
			Payload: map[string]any{"task": row},
		})
	}
	return row, nil
}

func (s *Task) List(ctx context.Context, caller, projectID uuid.UUID) ([]dbgen.ListTaskCardsByProjectRow, error) {
	if _, err := s.proj.Get(ctx, caller, projectID); err != nil {
		return nil, err
	}
	return s.q.ListTaskCardsByProject(ctx, projectID)
}

// Get returns a single task card. Caller must be a member of the project's
// workspace. Used by the brainrot CLI's `task get` command and any future
// consumer that wants a card by id without a project parameter.
func (s *Task) Get(ctx context.Context, caller, taskID uuid.UUID) (dbgen.TaskCard, error) {
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return dbgen.TaskCard{}, err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return dbgen.TaskCard{}, err
	}
	if _, err := s.ws.RoleFor(ctx, p.WorkspaceID, caller); err != nil {
		return dbgen.TaskCard{}, ErrForbidden
	}
	return row, nil
}

func (s *Task) SetStatus(ctx context.Context, caller, taskID uuid.UUID, status string) error {
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	switch status {
	case "open", "in_progress", "done", "blocked", "archived":
	default:
		return ErrInvalidArg
	}
	return s.q.UpdateTaskCardStatus(ctx, dbgen.UpdateTaskCardStatusParams{ID: taskID, Status: status})
}

// UpdateMeta patches the editable metadata of a task card. Either title or
// summary (or both) may be supplied; nil pointers mean "leave unchanged" and
// the sqlc query handles the COALESCE. Empty title (after TrimSpace) is
// rejected so the kanban / picker never shows an orphan card.
//
// Auth mirrors SetStatus: owner/editor only.
func (s *Task) UpdateMeta(ctx context.Context, caller, taskID uuid.UUID, title, summary *string) error {
	if title == nil && summary == nil {
		return ErrInvalidArg
	}
	if title != nil && strings.TrimSpace(*title) == "" {
		return ErrInvalidArg
	}
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}

	params := dbgen.UpdateTaskCardMetaParams{ID: taskID}
	if title != nil {
		params.Title = pgtype.Text{String: *title, Valid: true}
	}
	if summary != nil {
		params.Summary = pgtype.Text{String: *summary, Valid: true}
	}
	if err := s.q.UpdateTaskCardMeta(ctx, params); err != nil {
		return err
	}

	if s.bus != nil {
		// Build the event payload from the row we already loaded above plus
		// the patched fields. Don't re-GET — a refetch failure would silently
		// drop the WS fanout and leave the UI showing stale data with no log.
		updated := row
		if title != nil {
			updated.Title = *title
		}
		if summary != nil {
			updated.Summary = *summary
		}
		s.bus.Publish(events.Event{
			Type:    events.TaskUpdated,
			Scope:   "project",
			ID:      updated.ProjectID,
			Payload: map[string]any{"task": updated},
		})
	}
	return nil
}

// CancelActiveRun atomically cancels the in-flight run on this card (if any)
// AND clears the `queued` metadata flag from every user message on the card,
// so a future successful run does not resurrect them via promoteQueued.
// Returns the canceled run ID and runtime ID so the caller can notify the daemon.
func (s *Task) CancelActiveRun(ctx context.Context, caller, taskID uuid.UUID) (runID, runtimeID uuid.UUID, err error) {
	row, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	p, err := s.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return uuid.Nil, uuid.Nil, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	r, err := qtx.CancelActiveRunForCard(ctx, taskID)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := qtx.ClearQueuedMessagesForCard(ctx, taskID); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	return r.ID, r.RuntimeID, nil
}

// SetAutoCallback toggles whether this card's run completions auto-post a
// cross-card callback to the project's main card. RBAC: owner/editor.
func (s *Task) SetAutoCallback(ctx context.Context, caller, taskID uuid.UUID, on bool) error {
	card, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return err
	}
	p, err := s.proj.Get(ctx, caller, card.ProjectID)
	if err != nil {
		return err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	return s.q.SetTaskAutoCallback(ctx, dbgen.SetTaskAutoCallbackParams{ID: taskID, AutoCallback: on})
}

// FireManualCallback posts a cross-card callback for this card's latest terminal
// run into the project's main card (the "回调 Jeff" button). RBAC: owner/editor.
func (s *Task) FireManualCallback(ctx context.Context, caller, taskID uuid.UUID) error {
	card, err := s.q.GetTaskCard(ctx, taskID)
	if err != nil {
		return err
	}
	p, err := s.proj.Get(ctx, caller, card.ProjectID)
	if err != nil {
		return err
	}
	if err := s.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return err
	}
	if card.Kind == "main" {
		return errors.New("cannot callback from a main card")
	}
	main, err := s.q.GetMainCardByProject(ctx, card.ProjectID)
	if err != nil {
		return errors.New("project has no main card")
	}
	if main.ManagerAgentID == nil {
		return errors.New("main card has no manager")
	}
	run, err := s.q.GetLatestTerminalRunForCard(ctx, taskID)
	if err != nil {
		return errors.New("no completed run on this card")
	}
	lastText := ""
	if run.Status == "done" {
		rid := run.ID
		// GetLastAssistantTextForRun already extracts the nested text from the
		// two-level daemon wire shape and filters to the last assistant_text row
		// (mirror of triggerCrossCardCallback). ErrNoRows → no text, leave empty.
		if txt, err := s.q.GetLastAssistantTextForRun(ctx, &rid); err == nil {
			lastText = txt
		}
	}
	errText := ""
	if run.Status == "failed" && run.Error.Valid {
		errText = run.Error.String
	}
	content := buildCallbackContent(callbackInput{
		Status:      run.Status,
		ChildCardID: card.ID,
		RunID:       run.ID,
		// CB-4: Depth is hardcoded to 1 here (the manual path bypasses the auto
		// trigger's depth param). Nothing reads callback_depth back to re-seed a
		// subsequent call, so the maxCallbackDepth guard in callback.go is dead
		// loop protection — see its doc comment.
		Depth:      1,
		ChildTitle: card.Title,
		LastText:   lastText,
		ErrText:    errText,
	})
	cb, _ := json.Marshal(content)
	sysMsg, err := s.q.InsertSystemMessage(ctx, dbgen.InsertSystemMessageParams{TaskCardID: main.ID, Content: cb})
	if err != nil {
		return err
	}
	// Wake Jeff (best-effort; mirror triggerCrossCardCallback). Unbound → skip.
	// A wake failure must never fail the manual callback (the message already
	// posted). ON CONFLICT DO NOTHING dedupes when "Jeff already has an active
	// run": the message landed above but the enqueue is skipped. CB-5: that
	// dropped callback is NOT consumed automatically at Jeff's current run
	// completion — it waits until Jeff is next re-enqueued by some other trigger
	// (see the CB-5 note in triggerCrossCardCallback for the full liveness gap).
	if jeff, jErr := s.q.GetAgent(ctx, *main.ManagerAgentID); jErr == nil && jeff.RuntimeID != nil {
		snap, _ := marshalAgentSnapshot(jeff)
		triggerID := sysMsg.ID
		_, _ = s.q.EnqueueTask(ctx, dbgen.EnqueueTaskParams{
			WorkspaceID:      p.WorkspaceID,
			TaskCardID:       main.ID,
			AgentID:          *main.ManagerAgentID,
			RuntimeID:        *jeff.RuntimeID,
			TriggerMessageID: &triggerID,
			AgentSnapshot:    snap,
			SessionID:        resumeSession(ctx, s.q, main.ID, *main.ManagerAgentID),
		})
	}
	if s.bus != nil {
		s.bus.Publish(events.Event{
			Type: events.TaskCallback, Scope: "task", ID: main.ID,
			Payload: map[string]any{"child_card_id": card.ID, "run_id": run.ID, "status": run.Status},
		})
	}
	return nil
}
