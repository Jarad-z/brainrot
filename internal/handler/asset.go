package handler

import (
	"net/http"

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
