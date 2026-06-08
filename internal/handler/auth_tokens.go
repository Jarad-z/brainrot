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

// AuthTokenHandler exposes Personal Access Token (PAT) CRUD.
//
// All endpoints require session auth — minting / listing / revoking PATs
// from a PAT-authenticated request is rejected with 403, to prevent a leaked
// PAT from being used to mint replacement long-lived credentials.
type AuthTokenHandler struct{ Svc *service.Auth }

type createPATReq struct {
	Name      string `json:"name"`
	ExpiresAt string `json:"expires_at,omitempty"` // RFC3339; empty → never
}

func (h *AuthTokenHandler) Create(w http.ResponseWriter, r *http.Request) {
	if middleware.IsAuthViaPAT(r.Context()) {
		http.Error(w, "PAT cannot mint PATs; sign in with a browser session", http.StatusForbidden)
		return
	}
	var req createPATReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Name == "" {
		http.Error(w, "name is required", http.StatusBadRequest)
		return
	}
	var expPtr *time.Time
	if req.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, req.ExpiresAt)
		if err != nil {
			http.Error(w, "expires_at must be RFC3339", http.StatusBadRequest)
			return
		}
		if !t.After(time.Now()) {
			http.Error(w, "expires_at must be in the future", http.StatusBadRequest)
			return
		}
		expPtr = &t
	}
	u, _ := middleware.UserFromCtx(r.Context())
	res, err := h.Svc.CreatePAT(r.Context(), u.ID, req.Name, expPtr, nil)
	if err != nil {
		http.Error(w, "could not create token", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusCreated, res)
}

func (h *AuthTokenHandler) List(w http.ResponseWriter, r *http.Request) {
	if middleware.IsAuthViaPAT(r.Context()) {
		http.Error(w, "PAT cannot list PATs; sign in with a browser session", http.StatusForbidden)
		return
	}
	u, _ := middleware.UserFromCtx(r.Context())
	rows, err := h.Svc.ListPATs(r.Context(), u.ID)
	if err != nil {
		http.Error(w, "list failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, rows)
}

func (h *AuthTokenHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	if middleware.IsAuthViaPAT(r.Context()) {
		http.Error(w, "PAT cannot revoke PATs; sign in with a browser session", http.StatusForbidden)
		return
	}
	idStr := chi.URLParam(r, "id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	u, _ := middleware.UserFromCtx(r.Context())
	if err := h.Svc.RevokePAT(r.Context(), u.ID, id); err != nil {
		if errors.Is(err, service.ErrPATNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, "revoke failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
