// Package handler — marketplace.go owns the marketplace HTTP surface:
// publish/unpublish toggles on an agent, search/get of public agents, and
// install/list/uninstall of agent installs in a workspace. Business rules
// (publisher-only publish, member-only install, handle-conflict resolution)
// live in service.Marketplace — this file is a thin adapter that maps URL
// params to service calls and error sentinels to HTTP status codes.
package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

// MarketplaceHandler exposes 7 endpoints (wired in Task 7's router.go):
//   PATCH  /api/v1/agents/{agent_id}/publish
//   PATCH  /api/v1/agents/{agent_id}/unpublish
//   GET    /api/v1/marketplace/agents
//   GET    /api/v1/marketplace/agents/{agent_id}
//   POST   /api/v1/workspaces/{ws_id}/agent-installs
//   GET    /api/v1/workspaces/{ws_id}/agent-installs
//   DELETE /api/v1/workspaces/{ws_id}/agent-installs/{install_id}
type MarketplaceHandler struct {
	Svc *service.Marketplace
}

// publishReq is the body for PATCH /agents/{id}/publish. Description is
// optional — when nil/absent the publish flips visibility only.
type publishReq struct {
	Description *string `json:"description,omitempty"`
}

// Publish flips an agent to visibility=public. 403 if caller doesn't own the
// runtime the agent runs on.
func (h *MarketplaceHandler) Publish(w http.ResponseWriter, r *http.Request) {
	agentID, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	// Description is optional, so a missing/invalid body is tolerated — we
	// only fall through to the service with a nil Description in that case.
	var req publishReq
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	caller := middleware.MustUserID(r.Context())
	switch err := h.Svc.PublishAgent(r.Context(), agentID, caller, req.Description); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// Unpublish flips an agent back to visibility=private. Existing installs
// survive (service-layer decision — see Marketplace.UnpublishAgent comment).
func (h *MarketplaceHandler) Unpublish(w http.ResponseWriter, r *http.Request) {
	agentID, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch err := h.Svc.UnpublishAgent(r.Context(), agentID, caller); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// Search returns paginated marketplace cards. q is a free-text filter
// (matched against name/handle/description in the underlying query); limit
// defaults to 20 and is clamped server-side to [1, 100].
func (h *MarketplaceHandler) Search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	limit := 20
	if s := r.URL.Query().Get("limit"); s != "" {
		if n, e := strconv.Atoi(s); e == nil {
			limit = n
		}
	}
	offset := 0
	if s := r.URL.Query().Get("offset"); s != "" {
		if n, e := strconv.Atoi(s); e == nil {
			offset = n
		}
	}
	list, err := h.Svc.SearchPublicAgents(r.Context(), q, limit, offset)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// Get returns the marketplace detail view for a single public agent. 404 if
// the agent doesn't exist, is private, or is archived.
func (h *MarketplaceHandler) Get(w http.ResponseWriter, r *http.Request) {
	agentID, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	v, err := h.Svc.GetPublicAgent(r.Context(), agentID)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, v)
	case errors.Is(err, service.ErrAgentNotPublic):
		http.Error(w, "not_found", http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// installReq is the body for POST /workspaces/{ws_id}/agent-installs.
// AliasHandle is optional — when omitted the install adopts the source's
// handle; when provided it must not collide with any other handle (own or
// installed) already in the target workspace.
type installReq struct {
	SourceAgentID uuid.UUID `json:"source_agent_id"`
	AliasHandle   *string   `json:"alias_handle,omitempty"`
}

// Install records a marketplace agent into a workspace. Error mapping:
//   - 403 forbidden       caller is not owner/editor of the target ws
//   - 403 not_public      source agent isn't published
//   - 409 handle_conflict alias / source handle clashes with existing handle
//   - 409 already_installed same (ws, source_agent_id) pair already exists
func (h *MarketplaceHandler) Install(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req installReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.SourceAgentID == uuid.Nil {
		http.Error(w, "bad source_agent_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch err := h.Svc.InstallAgent(r.Context(), req.SourceAgentID, wsID, req.AliasHandle, caller); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrAgentNotPublic):
		http.Error(w, "not_public", http.StatusForbidden)
	case errors.Is(err, service.ErrHandleConflict):
		http.Error(w, "handle_conflict", http.StatusConflict)
	case errors.Is(err, service.ErrAlreadyInstalled):
		http.Error(w, "already_installed", http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// ListInstalls returns the install list for a workspace. Visible to any
// member (any role) since the @-mention list depends on it.
func (h *MarketplaceHandler) ListInstalls(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListInstalls(r.Context(), wsID, caller)
	if err != nil {
		if errors.Is(err, service.ErrForbidden) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// Uninstall removes an install. Caller must be owner/editor of the install's
// workspace (not the publisher's). 404 if the install doesn't exist.
func (h *MarketplaceHandler) Uninstall(w http.ResponseWriter, r *http.Request) {
	installID, err := uuid.Parse(chi.URLParam(r, "install_id"))
	if err != nil {
		http.Error(w, "bad install_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch err := h.Svc.UninstallAgent(r.Context(), installID, caller); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrInstallNotFound):
		http.Error(w, "not_found", http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}
