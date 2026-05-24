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
	Skills       []skillReq        `json:"skills"`
	Commands     []commandReq      `json:"commands"`
	Subagents    []subagentReq     `json:"subagents"`
	// Hooks is the verbatim hooks.json blob. Must be a JSON object (or
	// omitted). Daemon writes it to <plugin>/hooks/hooks.json.
	Hooks      json.RawMessage `json:"hooks"`
	PluginName string          `json:"plugin_name"`
}

type skillReq struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

type commandReq struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

type subagentReq struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

func toServiceSkills(in []skillReq) []service.SkillInput {
	if len(in) == 0 {
		return nil
	}
	out := make([]service.SkillInput, len(in))
	for i, s := range in {
		out[i] = service.SkillInput{Name: s.Name, Description: s.Description, Content: s.Content}
	}
	return out
}

func toServiceCommands(in []commandReq) []service.CommandInput {
	if len(in) == 0 {
		return nil
	}
	out := make([]service.CommandInput, len(in))
	for i, c := range in {
		out[i] = service.CommandInput{Name: c.Name, Description: c.Description, Content: c.Content}
	}
	return out
}

func toServiceSubagents(in []subagentReq) []service.SubagentInput {
	if len(in) == 0 {
		return nil
	}
	out := make([]service.SubagentInput, len(in))
	for i, s := range in {
		out[i] = service.SubagentInput{Name: s.Name, Description: s.Description, Content: s.Content}
	}
	return out
}

// List returns every agent callable in the workspace — both the workspace's
// own agents and any marketplace installs (with alias handles resolved). The
// response shape (AgentRefView) is a superset of the pre-marketplace AgentView:
// existing consumers continue to read id/handle/name/runtime_id/etc. as before,
// while marketplace-aware consumers read is_installed/effective_handle/install_id
// to render the own-vs-installed distinction.
func (h *AgentHandler) List(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	refs, err := h.Svc.ListAvailableAgents(r.Context(), wsID, caller)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusOK, toAgentRefViews(refs, wsID))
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
		Skills:       toServiceSkills(req.Skills),
		Commands:     toServiceCommands(req.Commands),
		Subagents:    toServiceSubagents(req.Subagents),
		Hooks:        req.Hooks,
		PluginName:   req.PluginName,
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

type patchAgentReq struct {
	Name         *string            `json:"name"`
	AvatarURL    *string            `json:"avatar_url"`
	Description  *string            `json:"description"`
	Instructions *string            `json:"instructions"`
	Model        *string            `json:"model"`
	CustomEnv    *map[string]string `json:"custom_env"`
	CustomArgs   *[]string          `json:"custom_args"`
	MCPConfig    *map[string]any    `json:"mcp_config"`
	Skills       *[]skillReq        `json:"skills"`
	Commands     *[]commandReq      `json:"commands"`
	Subagents    *[]subagentReq     `json:"subagents"`
	// Hooks: pointer-to-RawMessage so the handler can distinguish "field
	// omitted (or explicitly null)" — leave existing alone — from "send
	// {}" — clear back to the empty default. JSON null decodes to a nil
	// *json.RawMessage, same as absent; send `"hooks": {}` to clear.
	Hooks      *json.RawMessage `json:"hooks"`
	PluginName *string          `json:"plugin_name"`
}

func (h *AgentHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	ag, err := h.Svc.Get(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if _, err := h.Svc.ListByWorkspace(r.Context(), ag.WorkspaceID, caller); err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, toAgentView(ag))
}

func (h *AgentHandler) Patch(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	var req patchAgentReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	cur, err := h.Svc.Get(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	var curEnv map[string]string
	_ = json.Unmarshal(cur.CustomEnv, &curEnv)
	var curArgs []string
	_ = json.Unmarshal(cur.CustomArgs, &curArgs)
	var curMCP map[string]any
	_ = json.Unmarshal(cur.McpConfig, &curMCP)
	var curSkillsRaw []skillReq
	if len(cur.Skills) > 0 {
		_ = json.Unmarshal(cur.Skills, &curSkillsRaw)
	}
	var curCommandsRaw []commandReq
	if len(cur.Commands) > 0 {
		_ = json.Unmarshal(cur.Commands, &curCommandsRaw)
	}
	var curSubagentsRaw []subagentReq
	if len(cur.Subagents) > 0 {
		_ = json.Unmarshal(cur.Subagents, &curSubagentsRaw)
	}
	// Hooks is opaque on the wire — carry the DB bytes through as
	// RawMessage so the service sees the same shape regardless of whether
	// this PATCH overrides them.
	var curHooks json.RawMessage
	if len(cur.Hooks) > 0 {
		curHooks = json.RawMessage(cur.Hooks)
	}

	in := service.AgentInput{
		Name:         derefOr(req.Name, cur.Name),
		AvatarURL:    derefOr(req.AvatarURL, cur.AvatarUrl.String),
		Description:  derefOr(req.Description, cur.Description),
		Instructions: derefOr(req.Instructions, cur.Instructions),
		Model:        derefOr(req.Model, cur.Model.String),
		CustomEnv:    curEnv,
		CustomArgs:   curArgs,
		MCPConfig:    curMCP,
		Skills:       toServiceSkills(curSkillsRaw),
		Commands:     toServiceCommands(curCommandsRaw),
		Subagents:    toServiceSubagents(curSubagentsRaw),
		Hooks:        curHooks,
		PluginName:   derefOr(req.PluginName, cur.PluginName.String),
	}
	if req.CustomEnv != nil {
		in.CustomEnv = *req.CustomEnv
	}
	if req.CustomArgs != nil {
		in.CustomArgs = *req.CustomArgs
	}
	if req.MCPConfig != nil {
		in.MCPConfig = *req.MCPConfig
	}
	if req.Skills != nil {
		in.Skills = toServiceSkills(*req.Skills)
	}
	if req.Commands != nil {
		in.Commands = toServiceCommands(*req.Commands)
	}
	if req.Subagents != nil {
		in.Subagents = toServiceSubagents(*req.Subagents)
	}
	if req.Hooks != nil {
		in.Hooks = *req.Hooks
	}

	updated, err := h.Svc.Update(r.Context(), caller, id, in)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrForbidden) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, http.StatusOK, toAgentView(updated))
}

func derefOr(p *string, dflt string) string {
	if p == nil {
		return dflt
	}
	return *p
}
