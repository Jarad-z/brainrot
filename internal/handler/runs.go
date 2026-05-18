package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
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
	if rows == nil {
		rows = []dbgen.AgentTaskQueue{}
	}
	writeJSON(w, http.StatusOK, rows)
}
