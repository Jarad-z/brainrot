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
)

type DaemonHandler struct {
	Svc      *service.Runtime
	Run      *service.Run
	Artifact *service.Artifact
	Approval *service.Approval
}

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

type messageReq struct {
	Seq     int32          `json:"seq"`
	Role    string         `json:"role"`
	Content map[string]any `json:"content"`
}

func (h *DaemonHandler) Messages(w http.ResponseWriter, r *http.Request) {
	rt, _ := middleware.RuntimeFromCtx(r.Context())
	runID, err := uuid.Parse(chi.URLParam(r, "run_id"))
	if err != nil {
		http.Error(w, "bad run_id", http.StatusBadRequest)
		return
	}
	var req messageReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Role != "agent" {
		http.Error(w, "only agent role accepted from daemon", http.StatusBadRequest)
		return
	}
	mid, err := h.Run.AppendAgentMessage(r.Context(), rt.ID, runID, req.Seq, req.Content)
	if err != nil {
		if errors.Is(err, service.ErrRunNotForRuntime) {
			http.Error(w, "run not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"message_id": mid})
}

type completeReqD struct {
	Status    string `json:"status"`
	Error     string `json:"error"`
	SessionID string `json:"session_id"`
}

func (h *DaemonHandler) Complete(w http.ResponseWriter, r *http.Request) {
	rt, _ := middleware.RuntimeFromCtx(r.Context())
	runID, err := uuid.Parse(chi.URLParam(r, "run_id"))
	if err != nil {
		http.Error(w, "bad run_id", http.StatusBadRequest)
		return
	}
	var req completeReqD
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := h.Run.Complete(r.Context(), rt.ID, runID, req.Status, req.Error, req.SessionID); err != nil {
		if errors.Is(err, service.ErrRunNotForRuntime) {
			http.Error(w, "run not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *DaemonHandler) UploadArtifact(w http.ResponseWriter, r *http.Request) {
	rt, _ := middleware.RuntimeFromCtx(r.Context())
	runID, err := uuid.Parse(chi.URLParam(r, "run_id"))
	if err != nil {
		http.Error(w, "bad run_id", http.StatusBadRequest)
		return
	}
	if err := r.ParseMultipartForm(200 << 20); err != nil {
		http.Error(w, "form too large", http.StatusRequestEntityTooLarge)
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	id, err := h.Artifact.UploadFromDaemon(r.Context(), rt.ID, runID, hdr.Filename, hdr.Header.Get("Content-Type"), file)
	if err != nil {
		if errors.Is(err, service.ErrRunNotForRuntime) {
			http.Error(w, "run not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"artifact_id": id})
}

type approvalReqD struct {
	ToolName         string         `json:"tool_name"`
	ToolInput        map[string]any `json:"tool_input"`
	ExpiresInSeconds int            `json:"expires_in_seconds"`
}

func (h *DaemonHandler) RequestApproval(w http.ResponseWriter, r *http.Request) {
	rt, _ := middleware.RuntimeFromCtx(r.Context())
	runIDStr := chi.URLParam(r, "run_id")
	var req approvalReqD
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	ttl := time.Duration(req.ExpiresInSeconds) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	row, err := h.Approval.Request(r.Context(), rt.ID, runIDStr, req.ToolName, req.ToolInput, ttl)
	if err != nil {
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, service.ErrRunNotForRuntime):
			code = http.StatusNotFound
		case errors.Is(err, service.ErrApprovalAlreadyPending):
			code = http.StatusConflict
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"approval_id": row.ID})
}
