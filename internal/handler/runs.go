package handler

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// RunsHandler exposes per-task run history. Auth is delegated to GapHandler so
// the task→workspace member check stays in one place.
type RunsHandler struct {
	Svc *service.Run
	Gap *GapHandler
}

// RunView is the wire representation of agent_task_queue. We deliberately omit
// agent_snapshot — it embeds the agent's CustomEnv (API keys etc.) and must
// not leak to the frontend. metadata is dropped for the same reason: it can
// hold internal-only flags.
type RunView struct {
	ID               uuid.UUID   `json:"id"`
	WorkspaceID      uuid.UUID   `json:"workspace_id"`
	TaskCardID       uuid.UUID   `json:"task_card_id"`
	AgentID          uuid.UUID   `json:"agent_id"`
	RuntimeID        uuid.UUID   `json:"runtime_id"`
	TriggerMessageID *uuid.UUID  `json:"trigger_message_id"`
	SessionID        pgtype.Text `json:"session_id"`
	Status           string      `json:"status"`
	Error            pgtype.Text `json:"error"`
	CreatedAt        time.Time   `json:"created_at"`
	ClaimedAt        *time.Time  `json:"claimed_at"`
	StartedAt        *time.Time  `json:"started_at"`
	FinishedAt       *time.Time  `json:"finished_at"`
}

func toRunView(r dbgen.AgentTaskQueue) RunView {
	return RunView{
		ID: r.ID, WorkspaceID: r.WorkspaceID, TaskCardID: r.TaskCardID,
		AgentID: r.AgentID, RuntimeID: r.RuntimeID,
		TriggerMessageID: r.TriggerMessageID, SessionID: r.SessionID,
		Status: r.Status, Error: r.Error,
		CreatedAt: r.CreatedAt, ClaimedAt: r.ClaimedAt,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
	}
}

func (h *RunsHandler) List(w http.ResponseWriter, r *http.Request) {
	taskID, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Gap.AssertTaskMember(r, taskID, caller); err != nil {
		writeAuthErr(w, err)
		return
	}
	rows, err := h.Svc.ListByCard(r.Context(), taskID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	out := make([]RunView, 0, len(rows))
	for _, row := range rows {
		out = append(out, toRunView(row))
	}
	writeJSON(w, http.StatusOK, out)
}
