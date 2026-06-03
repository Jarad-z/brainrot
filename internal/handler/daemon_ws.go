package handler

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/service"
)

// daemonUpgrader is the daemon WS hub's own upgrader, separate from the browser
// hub's Origin-checked one. It may keep a permissive CheckOrigin because the
// daemon handshake authenticates via X-Runtime-Id/X-Runtime-Secret headers, not
// the session cookie — so it is not exposed to Cross-Site WebSocket Hijacking
// (a cross-site script cannot set those headers, nor are they ambient
// credentials a browser would attach). Keeping it distinct from the browser
// upgrader stops the two trust models from sharing one permissive var.
var daemonUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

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
	conn, err := daemonUpgrader.Upgrade(w, r, nil)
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
	//
	// Trade-off: this spawns a detached goroutine using context.Background,
	// which is intentional — we want the flip to happen even if the HTTP
	// handler ctx is canceled. On server shutdown the pool may be closed by
	// the time the sleep ends; we swallow that specific error class but log
	// anything unexpected.
	go func() {
		time.Sleep(1500 * time.Millisecond)
		if h.Hub.IsConnected(id) {
			return
		}
		if err := h.Svc.SetOnline(bgctx, id, false); err != nil {
			if !isPoolClosed(err) {
				log.Printf("daemon ws: SetOnline(false) runtime=%s: %v", id, err)
			}
		}
	}()
}

// isPoolClosed returns true for pgx errors that indicate the connection pool
// has been shut down. Used to silence the harmless tail-log at server exit
// when our deferred SetOnline(false) fires after the pool is gone.
func isPoolClosed(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "closed pool") ||
		strings.Contains(msg, "use of closed network connection")
}
