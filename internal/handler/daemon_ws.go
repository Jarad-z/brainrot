package handler

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/service"
)

type DaemonWSHandler struct {
	Hub *daemonws.Hub
	Svc *service.Runtime
}

func (h *DaemonWSHandler) Serve(w http.ResponseWriter, r *http.Request) {
	// Daemons authenticate with explicit headers (browsers can't easily set
	// Authorization on a WebSocket dial, but daemon clients can).
	idStr := r.Header.Get("X-Runtime-Id")
	secret := r.Header.Get("X-Runtime-Secret")
	id, err := uuid.Parse(idStr)
	if err != nil {
		http.Error(w, "missing X-Runtime-Id", http.StatusUnauthorized)
		return
	}
	if err := h.Svc.VerifySecret(r.Context(), id, secret); err != nil {
		http.Error(w, "invalid runtime credentials", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("daemon ws: upgrade error runtime=%s: %v", id, err)
		return
	}
	log.Printf("daemon ws: connected runtime=%s", id)

	// Flip online immediately so list endpoints reflect liveness without
	// waiting for the first heartbeat. Background ctx because r.Context is
	// canceled when the handler returns. See [[ws-handler-context]].
	bgctx := context.Background()
	if err := h.Svc.SetOnline(bgctx, id, true); err != nil {
		log.Printf("daemon ws: SetOnline(true) runtime=%s: %v", id, err)
	}

	c := daemonws.NewClient(id, conn, h.Hub)
	c.Run(bgctx)

	// Brief grace period before flipping offline so a transient drop +
	// reconnect doesn't briefly mark the runtime offline — that would let
	// the sweeper kill active runs as "runtime_offline". If the daemon
	// reconnects within the window, the hub already has the new client and
	// we leave online=true alone. See [[ws-handler-context]].
	go func() {
		time.Sleep(1500 * time.Millisecond)
		if h.Hub.IsConnected(id) {
			return
		}
		if err := h.Svc.SetOnline(bgctx, id, false); err != nil {
			log.Printf("daemon ws: SetOnline(false) runtime=%s: %v", id, err)
		}
	}()
}
