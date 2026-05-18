package daemon

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

func (d *Daemon) wakeupLoop(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if err := d.dialAndPump(ctx); err != nil {
			log.Printf("wakeup: %v (retry in %s)", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
	}
}

func (d *Daemon) dialAndPump(ctx context.Context) error {
	u, err := url.Parse(d.Cfg.ServerURL)
	if err != nil {
		return err
	}
	scheme := "ws"
	if u.Scheme == "https" {
		scheme = "wss"
	}
	wsURL := scheme + "://" + u.Host + "/api/daemon/ws"
	h := http.Header{}
	h.Set("X-Runtime-Id", d.Cfg.RuntimeID)
	h.Set("X-Runtime-Secret", d.Cfg.RuntimeSecret)
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, h)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Close the WS proactively when ctx is canceled; otherwise ReadMessage
	// below blocks until the server's ping/deadline (~30s), and during that
	// window the server cannot tell we've gone away.
	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		var msg map[string]any
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		switch msg["type"] {
		case "task_available":
			d.tryClaim(ctx)
		case "task_cancel":
			if rid, ok := msg["run_id"].(string); ok {
				if parsed, err := uuid.Parse(rid); err == nil {
					d.cancelRun(parsed)
				}
			}
		case "approval_decided":
			d.onApprovalDecided(msg)
		}
	}
}

func (d *Daemon) cancelRun(runID uuid.UUID) {
	if v, ok := d.runs.Load(runID); ok {
		v.(*Run).Cancel()
	}
}

func (d *Daemon) onApprovalDecided(msg map[string]any) {
	runID, _ := uuid.Parse(asString(msg["run_id"]))
	appID, _ := uuid.Parse(asString(msg["approval_id"]))
	decisionStr := asString(msg["decision"])
	if v, ok := d.runs.Load(runID); ok {
		run := v.(*Run)
		run.mu.Lock()
		ch, ok := run.approvalChans[appID]
		run.mu.Unlock()
		if ok {
			select {
			case ch <- backend.ApprovalDecision(decisionStr):
			default:
			}
		}
	}
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}
