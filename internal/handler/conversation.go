package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type ConversationHandler struct {
	Svc *service.Conversation
}

func (h *ConversationHandler) List(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListConversations(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (h *ConversationHandler) GetMessages(w http.ResponseWriter, r *http.Request) {
	convID, err := uuid.Parse(chi.URLParam(r, "conv_id"))
	if err != nil {
		http.Error(w, "bad conv_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	var before time.Time
	if s := r.URL.Query().Get("before"); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			before = t
		}
	}
	limit := 50
	if s := r.URL.Query().Get("limit"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			limit = n
		}
	}
	msgs, err := h.Svc.GetMessages(r.Context(), caller, convID, before, limit)
	switch {
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, msgs)
}

type sendDMReq struct {
	PeerUserID uuid.UUID `json:"peer_user_id"`
	Body       string    `json:"body"`
}

func (h *ConversationHandler) Send(w http.ResponseWriter, r *http.Request) {
	var req sendDMReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	dm, err := h.Svc.Send(r.Context(), caller, req.PeerUserID, req.Body)
	switch {
	case errors.Is(err, service.ErrNotFriends):
		http.Error(w, "not_friends", http.StatusForbidden)
		return
	case errors.Is(err, service.ErrBlockedByPeer), errors.Is(err, service.ErrBlockedByMe):
		http.Error(w, "blocked", http.StatusForbidden)
		return
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, dm)
}

type markReadReq struct {
	UpTo time.Time `json:"up_to"`
}

func (h *ConversationHandler) MarkRead(w http.ResponseWriter, r *http.Request) {
	convID, err := uuid.Parse(chi.URLParam(r, "conv_id"))
	if err != nil {
		http.Error(w, "bad conv_id", http.StatusBadRequest)
		return
	}
	var req markReadReq
	_ = json.NewDecoder(r.Body).Decode(&req)
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.MarkRead(r.Context(), caller, convID, req.UpTo); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
