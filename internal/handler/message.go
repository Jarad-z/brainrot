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

type MessageHandler struct {
	Svc      *service.Message
	OnWakeup func(runtimeID uuid.UUID)
}

type appendMsgReq struct {
	Content struct {
		Text     string   `json:"text"`
		Mentions []string `json:"mentions"`
	} `json:"content"`
}

func (h *MessageHandler) List(w http.ResponseWriter, r *http.Request) {
	cardID, _ := uuid.Parse(chi.URLParam(r, "task_id"))
	caller := middleware.MustUserID(r.Context())
	msgs, err := h.Svc.ListByCard(r.Context(), caller, cardID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, toMessageViews(msgs))
}

func (h *MessageHandler) Append(w http.ResponseWriter, r *http.Request) {
	cardID, _ := uuid.Parse(chi.URLParam(r, "task_id"))
	var req appendMsgReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	msg, runs, err := h.Svc.AppendUser(r.Context(), caller, cardID, req.Content.Text, req.Content.Mentions)
	if err != nil {
		code := http.StatusBadRequest
		if errors.Is(err, service.ErrProjectScopeViolation) {
			code = http.StatusForbidden
		}
		http.Error(w, err.Error(), code)
		return
	}
	if h.OnWakeup != nil {
		seen := map[uuid.UUID]struct{}{}
		for _, run := range runs {
			if _, dup := seen[run.RuntimeID]; dup {
				continue
			}
			seen[run.RuntimeID] = struct{}{}
			h.OnWakeup(run.RuntimeID)
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"message": toMessageView(msg),
		"runs":    runs,
	})
}
