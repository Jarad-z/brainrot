//go:build integration

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestBrowserWS_SubscribeReceivesScopedEvent(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)

	bus := events.NewBus()
	hub := realtime.NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// listener: bus -> hub
	stop := make(chan struct{})
	go func() { <-ctx.Done(); close(stop) }()
	ch := bus.Subscribe(stop)
	go func() {
		for ev := range ch {
			hub.Broadcast(ev)
		}
	}()

	r := chi.NewRouter()
	bws := &handler.BrowserWSHandler{Hub: hub}
	ah := &handler.AuthHandler{Svc: authS}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
	})
	r.Route("/ws", func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Get("/", bws.Serve)
	})

	s := httptest.NewServer(r)
	defer s.Close()
	c := http.Client{}

	regBody, _ := json.Marshal(map[string]string{"email": "ws@x", "name": "W", "password": "abcdefgh"})
	resp, err := c.Post(s.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(regBody))
	require.NoError(t, err)
	resp.Body.Close()
	loginBody, _ := json.Marshal(map[string]string{"email": "ws@x", "password": "abcdefgh"})
	resp, err = c.Post(s.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	require.NoError(t, err)
	cookies := resp.Cookies()
	resp.Body.Close()

	u, _ := url.Parse(s.URL)
	wsURL := "ws://" + u.Host + "/ws/"
	hh := http.Header{}
	for _, ck := range cookies {
		hh.Add("Cookie", ck.String())
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hh)
	require.NoError(t, err)
	defer conn.Close()

	taskID := uuid.New()
	sub := map[string]any{"type": "subscribe", "scope": "task", "id": taskID.String()}
	require.NoError(t, conn.WriteJSON(sub))
	time.Sleep(100 * time.Millisecond) // allow Subscribe to take effect

	bus.Publish(events.Event{
		Type: events.MessageAppended, Scope: "task", ID: taskID,
		Payload: map[string]any{"hello": "world"},
	})

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, data, err := conn.ReadMessage()
	require.NoError(t, err)
	require.Contains(t, string(data), "message.appended")
	require.Contains(t, string(data), taskID.String())
}

func TestBrowserWS_AutoUserScope(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)

	hub := realtime.NewHub()

	r := chi.NewRouter()
	bws := &handler.BrowserWSHandler{Hub: hub}
	ah := &handler.AuthHandler{Svc: authS}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
	})
	r.Route("/ws", func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Get("/", bws.Serve)
	})

	s := httptest.NewServer(r)
	defer s.Close()
	c := http.Client{}

	regBody, _ := json.Marshal(map[string]string{"email": "ws-auto@x", "name": "WA", "password": "abcdefgh"})
	resp, err := c.Post(s.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(regBody))
	require.NoError(t, err)
	var registered struct {
		ID uuid.UUID `json:"id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&registered))
	resp.Body.Close()
	require.NotEqual(t, uuid.Nil, registered.ID)

	loginBody, _ := json.Marshal(map[string]string{"email": "ws-auto@x", "password": "abcdefgh"})
	resp, err = c.Post(s.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	require.NoError(t, err)
	cookies := resp.Cookies()
	resp.Body.Close()

	u, _ := url.Parse(s.URL)
	wsURL := "ws://" + u.Host + "/ws/"
	hh := http.Header{}
	for _, ck := range cookies {
		hh.Add("Cookie", ck.String())
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, hh)
	require.NoError(t, err)
	defer conn.Close()

	// Give the server a moment to register and auto-subscribe the client.
	time.Sleep(100 * time.Millisecond)

	// NOTE: we deliberately do NOT send a subscribe frame. The whole point
	// of this test is that the server auto-subscribes the connection to
	// Scope{Name: ScopeUser, ID: userID}.
	hub.Broadcast(events.Event{
		Type:    "test.ping",
		Scope:   realtime.ScopeUser,
		ID:      registered.ID,
		Payload: map[string]any{"hi": "there"},
	})

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var ev events.Event
	require.NoError(t, conn.ReadJSON(&ev))
	require.Equal(t, "test.ping", ev.Type)
	require.Equal(t, realtime.ScopeUser, ev.Scope)
	require.Equal(t, registered.ID, ev.ID)
	require.Equal(t, "there", ev.Payload["hi"])
}
