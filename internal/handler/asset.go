package handler

import (
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type AssetHandler struct{ Svc *service.Asset }

func (h *AssetHandler) List(w http.ResponseWriter, r *http.Request) {
	pid, err := uuid.Parse(chi.URLParam(r, "project_id"))
	if err != nil {
		http.Error(w, "bad project_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	rows, err := h.Svc.ListByProject(r.Context(), caller, pid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h *AssetHandler) Upload(w http.ResponseWriter, r *http.Request) {
	pid, _ := uuid.Parse(chi.URLParam(r, "project_id"))
	if err := r.ParseMultipartForm(100 << 20); err != nil {
		http.Error(w, "form too large", http.StatusRequestEntityTooLarge)
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	caller := middleware.MustUserID(r.Context())
	row, err := h.Svc.Upload(r.Context(), caller, pid, hdr.Filename, hdr.Header.Get("Content-Type"), file)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, row)
}

// Delete removes a single asset (DB row + blob). Body is empty.
// Returns 204 on success. Failures from service.Delete (not found,
// forbidden) are mapped to 403 — same coarse mapping as Upload.
func (h *AssetHandler) Delete(w http.ResponseWriter, r *http.Request) {
	aid, err := uuid.Parse(chi.URLParam(r, "asset_id"))
	if err != nil {
		http.Error(w, "bad asset_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.Delete(r.Context(), caller, aid); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Download streams a single asset to a logged-in user. Used by the desktop
// shell (Electron downloads to a cache and opens with the system's default
// application) and by browsers that hit the URL directly.
//
// project_id in the URL is the access scope (cookie session must have view
// rights on that workspace via the asset's project membership); asset_id
// identifies the file. We do not separately verify project_id ↔ asset_id
// belong together — service.Get does the project lookup and role check.
func (h *AssetHandler) Download(w http.ResponseWriter, r *http.Request) {
	aid, err := uuid.Parse(chi.URLParam(r, "asset_id"))
	if err != nil {
		http.Error(w, "bad asset_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	row, rc, err := h.Svc.Get(r.Context(), caller, aid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	defer rc.Close()
	writeAssetHeaders(w, row.MimeType, row.SizeBytes, row.Sha256, row.Filename)
	_, _ = io.Copy(w, rc)
}

// DaemonDownload is the daemon-scoped counterpart to Download. Authenticated
// by RequireRuntime middleware; ownership is enforced by checking that the
// asset's project lives in the runtime's workspace (see service.GetForDaemon).
func (h *AssetHandler) DaemonDownload(w http.ResponseWriter, r *http.Request) {
	aid, err := uuid.Parse(chi.URLParam(r, "asset_id"))
	if err != nil {
		http.Error(w, "bad asset_id", http.StatusBadRequest)
		return
	}
	rt, err := middleware.RuntimeFromCtx(r.Context())
	if err != nil {
		http.Error(w, "no runtime in ctx", http.StatusUnauthorized)
		return
	}
	row, rc, err := h.Svc.GetForDaemon(r.Context(), rt.WorkspaceID, aid)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	defer rc.Close()
	writeAssetHeaders(w, row.MimeType, row.SizeBytes, row.Sha256, row.Filename)
	_, _ = io.Copy(w, rc)
}

// writeAssetHeaders sets Content-Type, Content-Length, ETag (sha256 quoted
// per RFC 7232), and Content-Disposition: inline. "inline" lets the desktop
// shell / browser try to render the file directly when it knows how (PDF,
// image, text); otherwise the user agent falls back to downloading.
func writeAssetHeaders(w http.ResponseWriter, mime string, size int64, sha256, filename string) {
	if mime == "" {
		mime = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("ETag", fmt.Sprintf("%q", sha256))
	// Quote filename for safety; this is plain ASCII when the upload came
	// from the web upload form (which only sends hdr.Filename verbatim).
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", filename))
}
