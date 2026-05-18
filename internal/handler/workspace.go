package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type WorkspaceHandler struct {
	Svc        *service.Workspace
	RuntimeSvc *service.Runtime
}

type createWorkspaceReq struct {
	Name string `json:"name"`
	Slug string `json:"slug"`
}

func (h *WorkspaceHandler) List(w http.ResponseWriter, r *http.Request) {
	uid := middleware.MustUserID(r.Context())
	wss, err := h.Svc.ListForUser(r.Context(), uid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if wss == nil {
		wss = []dbgen.Workspace{}
	}
	writeJSON(w, http.StatusOK, wss)
}

func (h *WorkspaceHandler) Get(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	ws, err := h.Svc.Get(r.Context(), wsID, caller)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (h *WorkspaceHandler) ListRuntimes(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.ListRuntimes(r.Context(), wsID, caller, h.RuntimeSvc)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	if rows == nil {
		rows = []dbgen.AgentRuntime{}
	}
	writeJSON(w, http.StatusOK, rows)
}

type patchWorkspaceReq struct {
	Name *string `json:"name"`
	Slug *string `json:"slug"`
}

func (h *WorkspaceHandler) Patch(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req patchWorkspaceReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	ws, err := h.Svc.Update(r.Context(), wsID, caller, req.Name, req.Slug)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusOK, ws)
}

func (h *WorkspaceHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req createWorkspaceReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	uid := middleware.MustUserID(r.Context())
	ws, err := h.Svc.Create(r.Context(), uid, req.Name, req.Slug)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, ws)
}

type addMemberReq struct {
	UserID string `json:"user_id"`
	Role   string `json:"role"`
}

func (h *WorkspaceHandler) AddMember(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req addMemberReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	target, err := uuid.Parse(req.UserID)
	if err != nil {
		http.Error(w, "user_id required", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.AddMember(r.Context(), wsID, caller, target, req.Role); err != nil {
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, service.ErrForbidden):
			code = http.StatusForbidden
		case errors.Is(err, service.ErrAlreadyMember):
			code = http.StatusConflict
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type installTokenResp struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

func (h *WorkspaceHandler) IssueInstallToken(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	tok, exp, err := h.RuntimeSvc.IssueInstallToken(r.Context(), wsID, caller, time.Hour)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, installTokenResp{Token: tok, ExpiresAt: exp})
}
