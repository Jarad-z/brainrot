package handler

import (
	"context"
	"net/http"

	"github.com/gorilla/websocket"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

type BrowserWSHandler struct{ Hub *realtime.Hub }

func (h *BrowserWSHandler) Serve(w http.ResponseWriter, r *http.Request) {
	user, err := middleware.UserFromCtx(r.Context())
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	// Use a fresh context: r.Context() is canceled the instant Serve returns,
	// which would kill the WebSocket pumps. The pumps watch their own conn
	// for close instead.
	c := realtime.NewClient(user.ID, conn, h.Hub)
	// Auto-subscribe to the user's personal event scope (DM, friend, invitation).
	// Other scopes (workspace/project/task) remain client-driven.
	if err := h.Hub.Subscribe(c, realtime.Scope{Name: realtime.ScopeUser, ID: user.ID}); err != nil {
		_ = conn.Close()
		return
	}
	go c.Run(context.Background())
}
