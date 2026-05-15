package daemonws

import (
	"context"
	"encoding/json"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

type Client struct {
	RuntimeID uuid.UUID
	conn      *websocket.Conn
	hub       *Hub
	outbound  chan []byte
	mu        sync.Mutex
	closed    bool
}

func NewClient(runtimeID uuid.UUID, conn *websocket.Conn, hub *Hub) *Client {
	return &Client{RuntimeID: runtimeID, conn: conn, hub: hub, outbound: make(chan []byte, 64)}
}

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
			log.Printf("daemonws: readPump closed runtime=%s: %v", c.RuntimeID, err)
			return
		}
		var msg map[string]any
		_ = json.Unmarshal(data, &msg)
		// daemon → server messages are not used in v1; reads exist to
		// drive pong handling and detect connection loss.
	}
}

func (c *Client) writePump(ctx context.Context) {
	pingTick := time.NewTicker(30 * time.Second)
	defer pingTick.Stop()
	for {
		select {
		case <-ctx.Done():
			log.Printf("daemonws: writePump ctx done runtime=%s", c.RuntimeID)
			return
		case b, ok := <-c.outbound:
			if !ok {
				log.Printf("daemonws: writePump outbound closed runtime=%s", c.RuntimeID)
				return
			}
			_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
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
