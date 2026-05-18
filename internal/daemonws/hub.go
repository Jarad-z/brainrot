package daemonws

import (
	"encoding/json"
	"sync"

	"github.com/google/uuid"
)

// Hub is a single-connection-per-runtime registry. Only one daemon process
// per runtime can be online at a time; opening a new connection kicks the
// old one (last-write-wins is correct here because the runtime ID is the
// daemon's identity, and two daemons with the same ID would race anyway).
type Hub struct {
	mu      sync.RWMutex
	clients map[uuid.UUID]*Client
}

func NewHub() *Hub { return &Hub{clients: map[uuid.UUID]*Client{}} }

func (h *Hub) Register(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if old, ok := h.clients[c.RuntimeID]; ok {
		old.Close()
	}
	h.clients[c.RuntimeID] = c
}

// IsConnected returns true if a client is currently registered for runtimeID.
// Used by handlers to decide whether to flip the runtime offline after a brief
// grace period (skips the flip when a new connection has already replaced the
// previous one, avoiding online=false flicker on transient reconnects).
func (h *Hub) IsConnected(runtimeID uuid.UUID) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.clients[runtimeID]
	return ok
}

func (h *Hub) Unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if cur, ok := h.clients[c.RuntimeID]; ok && cur == c {
		delete(h.clients, c.RuntimeID)
	}
}

// Send pushes a JSON message. Returns false if no client is connected for
// runtimeID, or if the client's outbound queue is full (slow consumer).
// Both are non-fatal — the daemon will pick up missed work from the next
// poll cycle.
func (h *Hub) Send(runtimeID uuid.UUID, msg any) bool {
	h.mu.RLock()
	c, ok := h.clients[runtimeID]
	h.mu.RUnlock()
	if !ok {
		return false
	}
	b, _ := json.Marshal(msg)
	select {
	case c.outbound <- b:
		return true
	default:
		return false
	}
}
