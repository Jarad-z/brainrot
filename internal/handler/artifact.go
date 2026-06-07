package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type ArtifactHandler struct {
	Svc *service.Artifact
}

type patchArtifactReq struct {
	Excluded *bool `json:"excluded"`
}

// PatchExcluded toggles the excluded flag.
// Body: {"excluded": true|false}. 204 on success. 403 if viewer. 404 if unknown.
func (h *ArtifactHandler) PatchExcluded(w http.ResponseWriter, r *http.Request) {
	artifactID, err := uuid.Parse(chi.URLParam(r, "artifact_id"))
	if err != nil {
		http.Error(w, "bad artifact_id", http.StatusBadRequest)
		return
	}
	var req patchArtifactReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Excluded == nil {
		http.Error(w, "excluded field required", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.SetExcluded(r.Context(), caller, artifactID, *req.Excluded); err != nil {
		switch {
		case errors.Is(err, service.ErrForbidden):
			http.Error(w, err.Error(), http.StatusForbidden)
		case strings.Contains(err.Error(), "not found"):
			http.Error(w, err.Error(), http.StatusNotFound)
		default:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Download streams an artifact's bytes to a logged-in workspace member (any
// role). Auth + membership check live in service.Artifact.GetWithBlob. Served
// via serveBlob (http.ServeContent) so the browser gets Range / conditional
// requests for inline image/PDF preview (gap-31). This is the user-facing
// counterpart to DaemonDownload, mounted at GET /api/v1/artifacts/{id}/blob.
func (h *ArtifactHandler) Download(w http.ResponseWriter, r *http.Request) {
	aid, err := uuid.Parse(chi.URLParam(r, "artifact_id"))
	if err != nil {
		http.Error(w, "bad artifact_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	row, rc, err := h.Svc.GetWithBlob(r.Context(), caller, aid)
	if err != nil {
		writeBlobError(w, err)
		return
	}
	defer rc.Close()
	serveBlob(w, r, row.MimeType, row.Sha256, row.Filename, rc)
}

// DaemonDownload streams an artifact's bytes to a daemon. Authenticated by
// RequireRuntime middleware (header X-Runtime-Id + Bearer). Workspace
// containment is enforced in service.Artifact.GetForDaemon.
func (h *ArtifactHandler) DaemonDownload(w http.ResponseWriter, r *http.Request) {
	aid, err := uuid.Parse(chi.URLParam(r, "artifact_id"))
	if err != nil {
		http.Error(w, "bad artifact_id", http.StatusBadRequest)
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
