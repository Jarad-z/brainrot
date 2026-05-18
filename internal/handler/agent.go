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

type AgentHandler struct{ Svc *service.Agent }

type createAgentReq struct {
	RuntimeID    string            `json:"runtime_id"`
	Handle       string            `json:"handle"`
	Name         string            `json:"name"`
	AvatarURL    string            `json:"avatar_url"`
	Description  string            `json:"description"`
	Instructions string            `json:"instructions"`
	Model        string            `json:"model"`
	CustomEnv    map[string]string `json:"custom_env"`
	CustomArgs   []string          `json:"custom_args"`
	MCPConfig    map[string]any    `json:"mcp_config"`
}

func (h *AgentHandler) List(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	agents, err := h.Svc.ListByWorkspace(r.Context(), wsID, caller)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusOK, toAgentViews(agents))
}

func (h *AgentHandler) Archive(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.Archive(r.Context(), id, caller); err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *AgentHandler) Create(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req createAgentReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	rtID, err := uuid.Parse(req.RuntimeID)
	if err != nil {
		http.Error(w, "bad runtime_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	ag, err := h.Svc.Create(r.Context(), caller, service.AgentInput{
		WorkspaceID:  wsID,
		RuntimeID:    rtID,
		Handle:       req.Handle,
		Name:         req.Name,
		AvatarURL:    req.AvatarURL,
		Description:  req.Description,
		Instructions: req.Instructions,
		Model:        req.Model,
		CustomEnv:    req.CustomEnv,
		CustomArgs:   req.CustomArgs,
		MCPConfig:    req.MCPConfig,
	})
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusCreated, toAgentView(ag))
}
