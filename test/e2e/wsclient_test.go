//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

type wsEvent struct {
	Type    string                 `json:"type"`
	Scope   string                 `json:"scope"`
	ID      uuid.UUID              `json:"id"`
	Payload map[string]interface{} `json:"payload"`
}

type wsClient struct {
	t      *testing.T
	conn   *websocket.Conn
	mu     sync.Mutex
	buf    []wsEvent
	closed bool
	err    error
}

// BrowserWS opens an authenticated browser-WS connection to the harness's
// /ws/ endpoint and starts a read goroutine. Cleanup is registered with t.
func (h *Harness) BrowserWS(t *testing.T, token string) *wsClient {
	t.Helper()
	u := "ws" + strings.TrimPrefix(h.Server.URL, "http") + "/ws/"
	hdr := http.Header{}
	hdr.Set("Authorization", "Bearer "+token)
	c, _, err := websocket.DefaultDialer.Dial(u, hdr)
	require.NoError(t, err)
	w := &wsClient{t: t, conn: c}
	go w.readLoop()
	t.Cleanup(func() { _ = c.Close() })
	return w
}

func (w *wsClient) readLoop() {
	for {
		_, raw, err := w.conn.ReadMessage()
		if err != nil {
			w.mu.Lock()
			w.closed = true
			w.err = err
			w.mu.Unlock()
			return
		}
		var ev wsEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			continue
		}
		w.mu.Lock()
		w.buf = append(w.buf, ev)
		w.mu.Unlock()
	}
}

func (w *wsClient) Subscribe(scope string, id uuid.UUID) {
	w.t.Helper()
	require.NoError(w.t, w.conn.WriteJSON(map[string]any{
		"type": "subscribe", "scope": scope, "id": id.String(),
	}))
}

func (w *wsClient) Unsubscribe(scope string, id uuid.UUID) {
	w.t.Helper()
	require.NoError(w.t, w.conn.WriteJSON(map[string]any{
		"type": "unsubscribe", "scope": scope, "id": id.String(),
	}))
}

// Expect drains the buffer until it finds a matching event, or fails after
// timeout. Returns the matched event so callers can inspect Payload.
func (w *wsClient) Expect(eventType, scope string, id uuid.UUID, timeout time.Duration) wsEvent {
	w.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		w.mu.Lock()
		for i, ev := range w.buf {
			if ev.Type == eventType && ev.Scope == scope && ev.ID == id {
				w.buf = append(w.buf[:i], w.buf[i+1:]...)
				w.mu.Unlock()
				return ev
			}
		}
		dump := append([]wsEvent(nil), w.buf...)
		closed := w.closed
		w.mu.Unlock()
		if closed {
			w.t.Fatalf("ws closed before event %s/%s/%s; buffer=%s",
				eventType, scope, id, dumpEvents(dump))
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("timeout waiting for %s/%s/%s after %s; buffer=%s",
				eventType, scope, id, timeout, dumpEvents(dump))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// MustNotReceive asserts that no event for the given scope/id arrives in d.
func (w *wsClient) MustNotReceive(scope string, id uuid.UUID, d time.Duration) {
	w.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		w.mu.Lock()
		for _, ev := range w.buf {
			if ev.Scope == scope && ev.ID == id {
				w.mu.Unlock()
				w.t.Fatalf("unexpected event %s/%s/%s received", ev.Type, scope, id)
			}
		}
		w.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
	}
}

func dumpEvents(evs []wsEvent) string {
	parts := make([]string, 0, len(evs))
	for _, ev := range evs {
		parts = append(parts, fmt.Sprintf("%s/%s/%s", ev.Type, ev.Scope, ev.ID))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
