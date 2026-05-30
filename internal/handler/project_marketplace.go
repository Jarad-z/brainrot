// Package handler — project_marketplace.go owns the project-template
// marketplace HTTP surface: publish a project as a template, push immutable
// versions, flip visibility, list a workspace's templates, search/get public
// templates, and fork a public template into a workspace. Business rules
// (owner/editor-only publish, public-only fork, manifest freeze, transactional
// clone) live in service.ProjectMarketplace — this file is a thin adapter that
// maps URL params to service calls and error sentinels to HTTP status codes.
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

// ProjectMarketplaceHandler exposes 7 endpoints (wired in Task 14's router.go):
//
//	POST  /api/v1/projects/{project_id}/publish
//	POST  /api/v1/templates/{template_id}/versions
//	PATCH /api/v1/templates/{template_id}/visibility
//	GET   /api/v1/workspaces/{ws_id}/templates
//	GET   /api/v1/marketplace/projects
//	GET   /api/v1/marketplace/projects/{template_id}
//	POST  /api/v1/workspaces/{ws_id}/project-forks
type ProjectMarketplaceHandler struct {
	Svc *service.ProjectMarketplace
}

// publishTemplateReq is the body for POST /projects/{project_id}/publish. Both
// fields are optional — when empty the service defaults to the source project's
// own name/description.
type publishTemplateReq struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Publish creates (or returns the existing) template whose source is the given
// project. 403 if the caller isn't owner/editor of the project's workspace.
func (h *ProjectMarketplaceHandler) Publish(w http.ResponseWriter, r *http.Request) {
	projectID, err := uuid.Parse(chi.URLParam(r, "project_id"))
	if err != nil {
		http.Error(w, "bad project_id", http.StatusBadRequest)
		return
	}
	// Name/description are optional, so a missing/invalid body is tolerated — we
	// fall through to the service with empty strings, which it defaults.
	var req publishTemplateReq
	if r.ContentLength > 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	caller := middleware.MustUserID(r.Context())
	switch tpl, err := h.Svc.PublishTemplate(r.Context(), projectID, caller, req.Name, req.Description); {
	case err == nil:
		writeJSON(w, http.StatusCreated, tpl)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// pushVersionReq is the body for POST /templates/{template_id}/versions.
type pushVersionReq struct {
	Version string `json:"version"`
}

// PushVersion freezes the template's source project into an immutable manifest
// version. A duplicate version string falls through to 400 (the service returns
// a plain error there, not a typed sentinel) — its message surfaces in the body.
func (h *ProjectMarketplaceHandler) PushVersion(w http.ResponseWriter, r *http.Request) {
	templateID, err := uuid.Parse(chi.URLParam(r, "template_id"))
	if err != nil {
		http.Error(w, "bad template_id", http.StatusBadRequest)
		return
	}
	var req pushVersionReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Version == "" {
		http.Error(w, "version required", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch ver, err := h.Svc.PushTemplateVersion(r.Context(), templateID, caller, req.Version); {
	case err == nil:
		writeJSON(w, http.StatusCreated, ver)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrTemplateNotFound):
		http.Error(w, "not_found", http.StatusNotFound)
	case errors.Is(err, service.ErrTemplateNoVersion):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// setVisibilityReq is the body for PATCH /templates/{template_id}/visibility.
type setVisibilityReq struct {
	Public bool `json:"public"`
}

// SetVisibility flips a template between public and private. 403 if the caller
// isn't owner/editor of the owning workspace, 404 if the template doesn't exist.
func (h *ProjectMarketplaceHandler) SetVisibility(w http.ResponseWriter, r *http.Request) {
	templateID, err := uuid.Parse(chi.URLParam(r, "template_id"))
	if err != nil {
		http.Error(w, "bad template_id", http.StatusBadRequest)
		return
	}
	var req setVisibilityReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch err := h.Svc.SetVisibility(r.Context(), templateID, caller, req.Public); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrTemplateNotFound):
		http.Error(w, "not_found", http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// ListByWorkspace returns every (non-archived) template owned by a workspace.
// Any member may view. 403 if the caller isn't a member at all.
func (h *ProjectMarketplaceHandler) ListByWorkspace(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch rows, err := h.Svc.ListByWorkspace(r.Context(), wsID, caller); {
	case err == nil:
		writeJSON(w, http.StatusOK, rows)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// Search returns paginated public-template cards. q is a free-text filter;
// limit defaults to 20 and offset to 0 (the service clamps limit to [1, 100]).
func (h *ProjectMarketplaceHandler) Search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	limit := queryIntDefault(r, "limit", 20)
	offset := queryIntDefault(r, "offset", 0)
	views, err := h.Svc.SearchPublicTemplates(r.Context(), q, int32(limit), int32(offset))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, views)
}

// Get returns the marketplace detail view for a single public template. 404 if
// the template doesn't exist, is private, or is archived.
func (h *ProjectMarketplaceHandler) Get(w http.ResponseWriter, r *http.Request) {
	templateID, err := uuid.Parse(chi.URLParam(r, "template_id"))
	if err != nil {
		http.Error(w, "bad template_id", http.StatusBadRequest)
		return
	}
	switch view, err := h.Svc.GetPublicTemplate(r.Context(), templateID); {
	case err == nil:
		writeJSON(w, http.StatusOK, view)
	case errors.Is(err, service.ErrTemplateNotPublic):
		http.Error(w, "not_found", http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// forkReq is the body for POST /workspaces/{ws_id}/project-forks. VersionID is
// optional — when absent the template's latest version is forked. Note: the
// forked project's name comes from the manifest (ForkTemplate takes no name
// param), so this struct intentionally carries none.
type forkReq struct {
	TemplateID string  `json:"template_id"`
	VersionID  *string `json:"version_id,omitempty"`
}

// Fork clones a public template into the target workspace as a fresh project +
// agents + cards + history. Error mapping:
//   - 403 forbidden    caller is not owner/editor of the target ws
//   - 404 not_found    template doesn't exist
//   - 404 not_public   template is private and not owned by the target ws
//   - 400 no_version   template has no version to fork
func (h *ProjectMarketplaceHandler) Fork(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req forkReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	templateID, err := uuid.Parse(req.TemplateID)
	if err != nil {
		http.Error(w, "bad template_id", http.StatusBadRequest)
		return
	}
	// version_id is optional: pass &vid only when present and well-formed.
	var versionID *uuid.UUID
	if req.VersionID != nil && *req.VersionID != "" {
		vid, err := uuid.Parse(*req.VersionID)
		if err != nil {
			http.Error(w, "bad version_id", http.StatusBadRequest)
			return
		}
		versionID = &vid
	}
	caller := middleware.MustUserID(r.Context())
	switch proj, err := h.Svc.ForkTemplate(r.Context(), templateID, wsID, caller, versionID); {
	case err == nil:
		writeJSON(w, http.StatusCreated, proj)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrTemplateNotPublic):
		http.Error(w, "not_found", http.StatusNotFound)
	case errors.Is(err, service.ErrTemplateNotFound):
		http.Error(w, "not_found", http.StatusNotFound)
	case errors.Is(err, service.ErrTemplateNoVersion):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// queryIntDefault reads a non-negative-ish integer query param, falling back to
// def when the param is absent or unparseable. No clamping here — callers (or
// the service) own the valid range.
func queryIntDefault(r *http.Request, key string, def int) int {
	if s := r.URL.Query().Get(key); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			return n
		}
	}
	return def
}
