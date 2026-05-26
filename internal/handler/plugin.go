// Package handler — plugin.go owns the plugin HTTP surface:
//   - Plugin CRUD + version push under a workspace owner.
//   - Marketplace browse for public plugins.
//   - Workspace-level install + agent-level attach/detach.
//   - Runtime-auth blob download for the daemon overlay.
//
// All business rules and RBAC live in service.PluginService.
package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

const pluginZipMaxByteHandler = 2 * 1024 * 1024 // mirrors service.pluginZipMaxByte

type PluginHandler struct {
	Svc *service.PluginService
}

// Push uploads a new plugin version. Body is multipart/form-data with one
// part named "plugin": the zip blob. Server re-validates manifest +
// computes sha256; client-side claims about either are advisory only.
//
// Two cases handled atomically inside the service:
//   - First push of a name → CreatePlugin + first version.
//   - Subsequent push → append plugin_version, update latest_version_id.
func (h *PluginHandler) Push(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	// LimitReader caps total request body; multipart parser respects it.
	r.Body = http.MaxBytesReader(w, r.Body, int64(pluginZipMaxByteHandler)+8*1024)
	if err := r.ParseMultipartForm(int64(pluginZipMaxByteHandler) + 1024); err != nil {
		http.Error(w, "could not parse multipart: "+err.Error(), http.StatusBadRequest)
		return
	}
	f, hdr, err := r.FormFile("plugin")
	if err != nil {
		http.Error(w, "missing form file 'plugin'", http.StatusBadRequest)
		return
	}
	defer f.Close()
	if hdr.Size > int64(pluginZipMaxByteHandler) {
		http.Error(w, "plugin zip too large", http.StatusRequestEntityTooLarge)
		return
	}

	zipBytes, err := io.ReadAll(f)
	if err != nil {
		http.Error(w, "read upload: "+err.Error(), http.StatusBadRequest)
		return
	}
	pack, err := service.ValidatePluginZip(zipBytes)
	if err != nil {
		http.Error(w, "invalid plugin: "+err.Error(), http.StatusBadRequest)
		return
	}

	caller := middleware.MustUserID(r.Context())
	plugin, version, err := h.Svc.PushPluginVersion(r.Context(), wsID, caller, pack, bytesReader(zipBytes))
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, map[string]any{
			"plugin":  plugin,
			"version": version,
		})
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrPluginVersionConflict):
		http.Error(w, "version already exists", http.StatusConflict)
	case errors.Is(err, service.ErrPluginNameConflict):
		http.Error(w, "plugin name conflict", http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *PluginHandler) ListByOwner(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.ListPluginsByOwner(r.Context(), wsID, caller)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, rows)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *PluginHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "plugin_id"))
	if err != nil {
		http.Error(w, "bad plugin_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	plugin, err := h.Svc.GetPlugin(r.Context(), id, caller)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, plugin)
	case errors.Is(err, service.ErrPluginNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *PluginHandler) ListVersions(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "plugin_id"))
	if err != nil {
		http.Error(w, "bad plugin_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.ListPluginVersions(r.Context(), id, caller)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, rows)
	case errors.Is(err, service.ErrPluginNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *PluginHandler) DownloadVersion(w http.ResponseWriter, r *http.Request) {
	verID, err := uuid.Parse(chi.URLParam(r, "ver_id"))
	if err != nil {
		http.Error(w, "bad ver_id", http.StatusBadRequest)
		return
	}
	// Session/PAT auth was already enforced by the middleware. We don't
	// re-check workspace membership here — anyone who can see the plugin
	// (public or in their ws) and knows the version id can download. This
	// matches the threat model: plugin content is not secret, it just has
	// integrity (checksum) guarantees.
	rc, checksum, err := h.Svc.GetPluginVersionBlob(r.Context(), verID)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("ETag", `"`+checksum+`"`)
	_, _ = io.Copy(w, rc)
}

func (h *PluginHandler) Publish(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "plugin_id"))
	if err != nil {
		http.Error(w, "bad plugin_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	plugin, err := h.Svc.Publish(r.Context(), id, caller)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, plugin)
	case errors.Is(err, service.ErrPluginNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (h *PluginHandler) Unpublish(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "plugin_id"))
	if err != nil {
		http.Error(w, "bad plugin_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	plugin, err := h.Svc.Unpublish(r.Context(), id, caller)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, plugin)
	case errors.Is(err, service.ErrPluginNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (h *PluginHandler) Search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	rows, err := h.Svc.SearchMarketplace(r.Context(), q, limit, offset)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

// Workspace-level install / list / uninstall ------------------------------

type pluginInstallReq struct {
	SourcePluginID  uuid.UUID  `json:"source_plugin_id"`
	PinnedVersionID *uuid.UUID `json:"pinned_version_id,omitempty"`
}

func (h *PluginHandler) Install(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req pluginInstallReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.SourcePluginID == uuid.Nil {
		http.Error(w, "source_plugin_id required", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	row, err := h.Svc.Install(r.Context(), wsID, caller, req.SourcePluginID, req.PinnedVersionID)
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, row)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrPluginNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, service.ErrPluginNotPublished):
		http.Error(w, "plugin not published", http.StatusForbidden)
	case errors.Is(err, service.ErrPluginAlreadyInstalled):
		http.Error(w, "already installed", http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (h *PluginHandler) ListInstalls(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.ListWorkspaceInstalls(r.Context(), wsID, caller)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, rows)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (h *PluginHandler) Uninstall(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	installID, err := uuid.Parse(chi.URLParam(r, "install_id"))
	if err != nil {
		http.Error(w, "bad install_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	err = h.Svc.Uninstall(r.Context(), wsID, caller, installID)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// Agent attach/detach ------------------------------------------------------

type attachReq struct {
	PluginInstallID uuid.UUID `json:"plugin_install_id"`
}

func (h *PluginHandler) Attach(w http.ResponseWriter, r *http.Request) {
	agentID, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	var req attachReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.PluginInstallID == uuid.Nil {
		http.Error(w, "plugin_install_id required", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	err = h.Svc.AttachToAgent(r.Context(), agentID, caller, req.PluginInstallID)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrPluginInstallNotFound):
		http.Error(w, "install not found", http.StatusNotFound)
	case errors.Is(err, service.ErrPluginAttachConflict):
		http.Error(w, "agent and install must be in the same workspace", http.StatusBadRequest)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// SetAttachmentEnabled toggles the enabled bit on an existing agent ↔
// install binding without unbinding. Frontend uses it for an "enabled"
// switch in the agent detail page's Plugins section.
type setAttachmentEnabledReq struct {
	Enabled bool `json:"enabled"`
}

func (h *PluginHandler) SetAttachmentEnabled(w http.ResponseWriter, r *http.Request) {
	agentID, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	installID, err := uuid.Parse(chi.URLParam(r, "install_id"))
	if err != nil {
		http.Error(w, "bad install_id", http.StatusBadRequest)
		return
	}
	var req setAttachmentEnabledReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	err = h.Svc.SetAgentPluginEnabled(r.Context(), agentID, caller, installID, req.Enabled)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (h *PluginHandler) Detach(w http.ResponseWriter, r *http.Request) {
	agentID, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	installID, err := uuid.Parse(chi.URLParam(r, "install_id"))
	if err != nil {
		http.Error(w, "bad install_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	err = h.Svc.DetachFromAgent(r.Context(), agentID, caller, installID)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (h *PluginHandler) ListAgentPlugins(w http.ResponseWriter, r *http.Request) {
	agentID, err := uuid.Parse(chi.URLParam(r, "agent_id"))
	if err != nil {
		http.Error(w, "bad agent_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.ListAgentPlugins(r.Context(), agentID, caller)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, rows)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// Daemon-only blob download (X-Runtime auth, mounted under /api/daemon).
// Visibility: the daemon's workspace must have the plugin installed.
// Fixes the cross-workspace blob-leak hole that an earlier implementation
// had (any daemon could pull any version_id with no install check).
func (h *PluginHandler) DaemonDownload(w http.ResponseWriter, r *http.Request) {
	verID, err := uuid.Parse(chi.URLParam(r, "ver_id"))
	if err != nil {
		http.Error(w, "bad ver_id", http.StatusBadRequest)
		return
	}
	rid, err := middleware.RuntimeFromCtx(r.Context())
	if err != nil {
		http.Error(w, "no runtime in context", http.StatusUnauthorized)
		return
	}
	rc, checksum, err := h.Svc.GetPluginVersionBlobForRuntime(r.Context(), verID, rid.ID)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("ETag", `"`+checksum+`"`)
	if _, err := io.Copy(w, rc); err != nil {
		// At this point headers are sent; nothing useful to surface. Log.
		_ = fmt.Errorf("daemon blob copy: %w", err)
	}
}

// bytesReader returns a fresh reader over b. Kept as a helper for symmetry
// with how PushPluginVersion takes an io.Reader — multipart files are also
// readers but they're forward-only and would interfere with sha256 (which
// the service computed from the bytes already).
func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }
