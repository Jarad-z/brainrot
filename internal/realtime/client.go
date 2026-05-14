package realtime

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/zhangtema/brainrot/internal/events"
)

type Client struct {
	UserID   uuid.UUID
	conn     *websocket.Conn
	hub      *Hub
	outbound chan events.Event
	mu       sync.Mutex
	subs     map[string]struct{}
	closed   bool
}

func NewClient(userID uuid.UUID, conn *websocket.Conn, hub *Hub) *Client {
	return &Client{
		UserID:   userID,
		conn:     conn,
		hub:      hub,
		outbound: make(chan events.Event, 128),
		subs:     map[string]struct{}{},
	}
}

type inboundMsg struct {
	Type  string    `json:"type"`
	Scope string    `json:"scope"`
	ID    uuid.UUID `json:"id"`
}

// Run blocks until disconnect. Reads inbound subscribe/unsubscribe messages
// and writes outbound events from the hub.
func (c *Client) Run(ctx context.Context) {
	c.hub.Register(c)
	defer c.hub.Unregister(c)
	defer c.Close()

	go c.writePump(ctx)
	c.readPump(ctx)
}

func (c *Client) readPump(ctx context.Context) {
	c.conn.SetReadLimit(64 * 1024)
	_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(2 * time.Minute))
		return nil
	})
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var m inboundMsg
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		s := Scope{Name: m.Scope, ID: m.ID}
		switch m.Type {
		case "subscribe":
			_ = c.hub.Subscribe(c, s)
		case "unsubscribe":
			c.hub.Unsubscribe(c, s)
		}
	}
}

func (c *Client) writePump(ctx context.Context) {
	pingTick := time.NewTicker(45 * time.Second)
	defer pingTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-c.outbound:
			if !ok {
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteJSON(ev); err != nil {
				return
			}
		case <-pingTick.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	_ = c.conn.Close()
}
