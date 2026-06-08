package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type TaskHandler struct {
	Svc      *service.Task
	OnCancel func(runtimeID, runID uuid.UUID)
}

type createTaskReq struct {
	Title     string  `json:"title"`
	Summary   string  `json:"summary"`
	SortOrder float64 `json:"sort_order"`
}

func (h *TaskHandler) Create(w http.ResponseWriter, r *http.Request) {
	pid, _ := uuid.Parse(chi.URLParam(r, "project_id"))
	var req createTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	tc, err := h.Svc.Create(r.Context(), caller, pid, req.Title, req.Summary, req.SortOrder)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrProjectScopeViolation) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusCreated, tc)
}

func (h *TaskHandler) List(w http.ResponseWriter, r *http.Request) {
	pid, _ := uuid.Parse(chi.URLParam(r, "project_id"))
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.List(r.Context(), caller, pid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h *TaskHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	row, err := h.Svc.Get(r.Context(), caller, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, row)
}

type patchTaskReq struct {
	Status       *string `json:"status,omitempty"`
	Title        *string `json:"title,omitempty"`
	Summary      *string `json:"summary,omitempty"`
	AutoCallback *bool   `json:"auto_callback,omitempty"`
}

func (h *TaskHandler) Patch(w http.ResponseWriter, r *http.Request) {
	id, _ := uuid.Parse(chi.URLParam(r, "task_id"))
	var req patchTaskReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if req.Status != nil {
		if err := h.Svc.SetStatus(r.Context(), caller, id, *req.Status); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if req.Title != nil || req.Summary != nil {
		if err := h.Svc.UpdateMeta(r.Context(), caller, id, req.Title, req.Summary); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if req.AutoCallback != nil {
		if err := h.Svc.SetAutoCallback(r.Context(), caller, id, *req.AutoCallback); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// Callback handles POST /tasks/{task_id}/callback — manually posts a cross-card
// callback for the card's latest terminal run into the project's main card.
func (h *TaskHandler) Callback(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.FireManualCallback(r.Context(), caller, id); err != nil {
		// Distinguish RBAC denials from bad input (mirror agent.go/artifact.go):
		// a viewer/non-member must get 403, not 400. The service's remaining
		// untyped errors ("no main card" / "no terminal run") stay 400 until they
		// get typed sentinels (see CODE_REVIEW_SPEC CB-6 optional refinement).
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *TaskHandler) CancelRun(w http.ResponseWriter, r *http.Request) {
	id, _ := uuid.Parse(chi.URLParam(r, "task_id"))
	caller := middleware.MustUserID(r.Context())
	runID, runtimeID, err := h.Svc.CancelActiveRun(r.Context(), caller, id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if h.OnCancel != nil && runID != uuid.Nil {
		h.OnCancel(runtimeID, runID)
	}
	w.WriteHeader(http.StatusNoContent)
}
