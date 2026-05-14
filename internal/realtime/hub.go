package realtime

import (
	"sync"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/events"
)

// Caps protect the server from a misbehaving or malicious client opening
// thousands of subscriptions / connections.
const (
	MaxSubsPerClient = 50
	MaxConnsPerUser  = 5
)

type Hub struct {
	mu     sync.RWMutex
	rooms  map[string]map[*Client]struct{}
	byUser map[uuid.UUID][]*Client
}

func NewHub() *Hub {
	return &Hub{
		rooms:  map[string]map[*Client]struct{}{},
		byUser: map[uuid.UUID][]*Client{},
	}
}

// Register adds c to the per-user list. If the user exceeds MaxConnsPerUser,
// the oldest connection is closed (kick-oldest policy — protects the user's
// most recently opened tab from being kicked accidentally).
func (h *Hub) Register(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.byUser[c.UserID]
	list = append(list, c)
	if len(list) > MaxConnsPerUser {
		oldest := list[0]
		list = list[1:]
		oldest.Close()
	}
	h.byUser[c.UserID] = list
}

func (h *Hub) Unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, set := range h.rooms {
		delete(set, c)
		if len(set) == 0 {
			delete(h.rooms, k)
		}
	}
	list := h.byUser[c.UserID]
	for i, x := range list {
		if x == c {
			h.byUser[c.UserID] = append(list[:i], list[i+1:]...)
			break
		}
	}
}

func (h *Hub) Subscribe(c *Client, s Scope) error {
	c.mu.Lock()
	if len(c.subs) >= MaxSubsPerClient {
		c.mu.Unlock()
		return ErrTooManySubs
	}
	c.subs[s.Key()] = struct{}{}
	c.mu.Unlock()
	h.mu.Lock()
	if _, ok := h.rooms[s.Key()]; !ok {
		h.rooms[s.Key()] = map[*Client]struct{}{}
	}
	h.rooms[s.Key()][c] = struct{}{}
	h.mu.Unlock()
	return nil
}

func (h *Hub) Unsubscribe(c *Client, s Scope) {
	c.mu.Lock()
	delete(c.subs, s.Key())
	c.mu.Unlock()
	h.mu.Lock()
	if set, ok := h.rooms[s.Key()]; ok {
		delete(set, c)
	}
	h.mu.Unlock()
}

// Broadcast pushes ev to all clients in the matching room. Slow client
// outbound channels drop the event rather than block the hub.
func (h *Hub) Broadcast(ev events.Event) {
	key := Scope{Name: ev.Scope, ID: ev.ID}.Key()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.rooms[key] {
		select {
		case c.outbound <- ev:
		default:
		}
	}
}

var ErrTooManySubs = errClient("too many subscriptions")

type errClient string

func (e errClient) Error() string { return string(e) }
