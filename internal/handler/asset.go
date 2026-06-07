package handler

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	pgx "github.com/jackc/pgx/v5"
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
		writeBlobError(w, err)
		return
	}
	defer rc.Close()
	serveBlob(w, r, row.MimeType, row.Sha256, row.Filename, rc)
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
	serveBlob(w, r, row.MimeType, row.Sha256, row.Filename, rc)
}

// serveBlob streams a blob with Range / conditional-request support via
// http.ServeContent. ServeContent would sniff the Content-Type when empty, so
// we set it explicitly from the row's mime_type (no sniffing). It also sets
// Accept-Ranges, Content-Range, and Content-Length, and handles If-None-Match /
// Range → 206 / 416 / 304. We deliberately do NOT set Content-Length ourselves
// (it conflicts with 206). modtime is zero so ServeContent skips Last-Modified
// and lets the ETag drive conditional requests.
func serveBlob(w http.ResponseWriter, r *http.Request, mimeType, sha256, filename string, rc io.ReadSeeker) {
	w.Header().Set("Content-Type", resolveContentType(mimeType, filename))
	w.Header().Set("ETag", fmt.Sprintf("%q", sha256))
	// Quote filename for safety; this is plain ASCII when the upload came
	// from the web upload form (which only sends hdr.Filename verbatim).
	w.Header().Set("Content-Disposition", fmt.Sprintf("inline; filename=%q", filename))
	http.ServeContent(w, r, filename, time.Time{}, rc)
}

// resolveContentType picks the Content-Type to serve. Historically the daemon
// uploaded every artifact as application/octet-stream (multipart.CreateFormFile
// hardcodes it), so the stored mime_type is octet-stream for already-uploaded
// media. Browsers won't render an <img>/<video> whose bytes arrive as
// octet-stream, so when the stored type is empty or octet-stream we upgrade it
// from the filename extension. A real, specific stored type is always honored.
func resolveContentType(stored, filename string) string {
	if stored != "" && stored != "application/octet-stream" {
		return stored
	}
	if byExt := mediaTypeForExt(filename); byExt != "" {
		return byExt
	}
	if stored != "" {
		return stored
	}
	return "application/octet-stream"
}

// mediaTypeForExt returns a pinned media Content-Type for the extensions the
// frontend previews inline, else the system registry, else "". Pinned first so
// .mp4/.webp resolve on hosts whose mime registry lacks them.
func mediaTypeForExt(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".avif":
		return "image/avif"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mov":
		return "video/quicktime"
	case ".m4v":
		return "video/x-m4v"
	}
	return mime.TypeByExtension(ext)
}

// writeBlobError maps service errors to the documented blob status codes,
// fixing the old "everything is 403" behavior so the 403-vs-404 contract holds.
// Mirrors the switch in ArtifactHandler.PatchExcluded. Order matters: a
// not-found row must 404, not 403, so we never leak existence via the status.
func writeBlobError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrForbidden), errors.Is(err, service.ErrNotMember):
		http.Error(w, err.Error(), http.StatusForbidden)
	case strings.Contains(err.Error(), "not found"), errors.Is(err, pgx.ErrNoRows):
		http.Error(w, err.Error(), http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
