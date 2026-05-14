package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type DaemonHandler struct{ Svc *service.Runtime }

type registerReqD struct {
	InstallToken string `json:"install_token"`
	Host         string `json:"host"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	Name         string `json:"name"`
}

type registerRespD struct {
	RuntimeID     uuid.UUID `json:"runtime_id"`
	RuntimeSecret string    `json:"runtime_secret"`
}

func (h *DaemonHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req registerReqD
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	rt, secret, err := h.Svc.Register(r.Context(), req.InstallToken, req.Host, req.OS, req.Arch, req.Name)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrInstallTokenInvalid) {
			code = http.StatusGone
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusCreated, registerRespD{RuntimeID: rt.ID, RuntimeSecret: secret})
}

type heartbeatReq struct {
	Online      bool   `json:"online"`
	ActiveTasks int    `json:"active_tasks"`
	Capacity    *int32 `json:"capacity,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func (h *DaemonHandler) Heartbeat(w http.ResponseWriter, r *http.Request) {
	id, _ := middleware.RuntimeFromCtx(r.Context())
	var req heartbeatReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := h.Svc.Heartbeat(r.Context(), id.ID, req.Online, req.Capacity); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type claimReq struct {
	Max int32 `json:"max"`
}

func (h *DaemonHandler) Claim(w http.ResponseWriter, r *http.Request) {
	id, _ := middleware.RuntimeFromCtx(r.Context())
	var req claimReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	tasks, err := h.Svc.ClaimTasks(r.Context(), id.ID, req.Max)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}
