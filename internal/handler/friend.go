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

type FriendHandler struct {
	Svc *service.Friend
}

type searchReq struct {
	Email string `json:"email"`
}

func (h *FriendHandler) Search(w http.ResponseWriter, r *http.Request) {
	var req searchReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" {
		http.Error(w, "email required", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	u, err := h.Svc.SearchUserByEmail(r.Context(), caller, req.Email)
	switch {
	case errors.Is(err, service.ErrUserNotFound):
		http.Error(w, "user_not_found", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

func (h *FriendHandler) List(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListFriends(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (h *FriendHandler) ListRequests(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListPendingRequests(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

type sendReq struct {
	ToUserID uuid.UUID `json:"to_user_id"`
}

func (h *FriendHandler) SendRequest(w http.ResponseWriter, r *http.Request) {
	var req sendReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	err := h.Svc.SendRequest(r.Context(), caller, req.ToUserID)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrSelfTarget):
		http.Error(w, "self_target", http.StatusBadRequest)
	case errors.Is(err, service.ErrAlreadyFriends), errors.Is(err, service.ErrRequestExists):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, service.ErrBlockedByMe):
		http.Error(w, "already_blocked", http.StatusConflict)
	case errors.Is(err, service.ErrBlockedByPeer):
		http.Error(w, "blocked", http.StatusForbidden)
	default:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

type friendDecideReq struct {
	Action string `json:"action"`
}

func (h *FriendHandler) DecideRequest(w http.ResponseWriter, r *http.Request) {
	fromID, err := uuid.Parse(chi.URLParam(r, "from_user_id"))
	if err != nil {
		http.Error(w, "bad from_user_id", http.StatusBadRequest)
		return
	}
	var req friendDecideReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch req.Action {
	case "accept":
		if err := h.Svc.AcceptRequest(r.Context(), caller, fromID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	case "decline":
		if err := h.Svc.DeclineRequest(r.Context(), caller, fromID); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *FriendHandler) Remove(w http.ResponseWriter, r *http.Request) {
	otherID, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		http.Error(w, "bad user_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.RemoveFriend(r.Context(), caller, otherID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *FriendHandler) Block(w http.ResponseWriter, r *http.Request) {
	otherID, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		http.Error(w, "bad user_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.Block(r.Context(), caller, otherID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *FriendHandler) Unblock(w http.ResponseWriter, r *http.Request) {
	otherID, err := uuid.Parse(chi.URLParam(r, "user_id"))
	if err != nil {
		http.Error(w, "bad user_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.Unblock(r.Context(), caller, otherID); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *FriendHandler) ListBlocked(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListBlocked(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}
