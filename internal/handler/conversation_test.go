//go:build integration

package handler_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// buildConvRouter wires AuthHandler and ConversationHandler at the routes
// defined in the Task 23 spec.
func buildConvRouter(authS *service.Auth, ch *handler.ConversationHandler) *chi.Mux {
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authS}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(authS))
			r.Get("/conversations", ch.List)
			r.Post("/conversations", ch.Send)
			r.Get("/conversations/{conv_id}/messages", ch.GetMessages)
			r.Post("/conversations/{conv_id}/read", ch.MarkRead)
		})
	})
	return r
}

// TestConvHandler_Send_NonFriend403 verifies that sending a DM to a non-friend
// returns 403 with body "not_friends".
func TestConvHandler_Send_NonFriend403(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	bus := events.NewBus()
	friendS := service.NewFriend(pool, q, bus)
	convS := service.NewConversation(pool, q, bus, friendS)
	ch := &handler.ConversationHandler{Svc: convS}

	srv := httptest.NewServer(buildConvRouter(authS, ch))
	t.Cleanup(srv.Close)

	_ = registerViaHTTP(t, srv, "alice2@x", "Alice", "pwpw1234")
	bID := registerViaHTTP(t, srv, "bob2@x", "Bob", "pwpw1234")
	cookiesA := loginCookies(t, srv, "alice2@x", "pwpw1234")

	body := fmt.Sprintf(`{"peer_user_id":%q,"body":"hi"}`, bID.String())
	req := authedReq(t, "POST", srv.URL+"/api/v1/conversations", body, cookiesA)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusForbidden, resp.StatusCode)
	bodyBytes, _ := io.ReadAll(resp.Body)
	require.Contains(t, string(bodyBytes), "not_friends")
}

// TestConvHandler_SendAndList verifies that after A sends a DM to B,
// B's conversation list shows 1 conversation with unread_count == 1.
func TestConvHandler_SendAndList(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	bus := events.NewBus()
	friendS := service.NewFriend(pool, q, bus)
	convS := service.NewConversation(pool, q, bus, friendS)
	ch := &handler.ConversationHandler{Svc: convS}

	srv := httptest.NewServer(buildConvRouter(authS, ch))
	t.Cleanup(srv.Close)

	aID := registerViaHTTP(t, srv, "alice3@x", "Alice", "pwpw1234")
	bID := registerViaHTTP(t, srv, "bob3@x", "Bob", "pwpw1234")
	cookiesA := loginCookies(t, srv, "alice3@x", "pwpw1234")
	cookiesB := loginCookies(t, srv, "bob3@x", "pwpw1234")

	// Build friendship via service directly (precondition, not system under test).
	ctx := t.Context()
	require.NoError(t, friendS.SendRequest(ctx, aID, bID))
	require.NoError(t, friendS.AcceptRequest(ctx, bID, aID))

	// A sends a DM to B.
	body := fmt.Sprintf(`{"peer_user_id":%q,"body":"hello"}`, bID.String())
	req := authedReq(t, "POST", srv.URL+"/api/v1/conversations", body, cookiesA)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var dm struct {
		ID             uuid.UUID `json:"id"`
		ConversationID uuid.UUID `json:"conversation_id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&dm))
	require.NotEqual(t, uuid.Nil, dm.ID)
	require.NotEqual(t, uuid.Nil, dm.ConversationID)

	// B lists conversations — should see 1 with unread_count == 1.
	listReq := authedReq(t, "GET", srv.URL+"/api/v1/conversations", "", cookiesB)
	listResp, err := http.DefaultClient.Do(listReq)
	require.NoError(t, err)
	defer listResp.Body.Close()
	require.Equal(t, http.StatusOK, listResp.StatusCode)

	var convs []struct {
		ID          uuid.UUID `json:"id"`
		UnreadCount int64     `json:"unread_count"`
	}
	require.NoError(t, json.NewDecoder(listResp.Body).Decode(&convs))
	require.Len(t, convs, 1)
	require.Equal(t, int64(1), convs[0].UnreadCount)
}

// TestConvHandler_MarkReadClears verifies that after B calls the mark-read
// endpoint, B's conversation list shows unread_count == 0.
func TestConvHandler_MarkReadClears(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	bus := events.NewBus()
	friendS := service.NewFriend(pool, q, bus)
	convS := service.NewConversation(pool, q, bus, friendS)
	ch := &handler.ConversationHandler{Svc: convS}

	srv := httptest.NewServer(buildConvRouter(authS, ch))
	t.Cleanup(srv.Close)

	aID := registerViaHTTP(t, srv, "alice4@x", "Alice", "pwpw1234")
	bID := registerViaHTTP(t, srv, "bob4@x", "Bob", "pwpw1234")
	cookiesA := loginCookies(t, srv, "alice4@x", "pwpw1234")
	cookiesB := loginCookies(t, srv, "bob4@x", "pwpw1234")

	// Build friendship via service directly.
	ctx := t.Context()
	require.NoError(t, friendS.SendRequest(ctx, aID, bID))
	require.NoError(t, friendS.AcceptRequest(ctx, bID, aID))

	// A sends a DM to B.
	body := fmt.Sprintf(`{"peer_user_id":%q,"body":"hello"}`, bID.String())
	sendReq := authedReq(t, "POST", srv.URL+"/api/v1/conversations", body, cookiesA)
	sendResp, err := http.DefaultClient.Do(sendReq)
	require.NoError(t, err)
	defer sendResp.Body.Close()
	require.Equal(t, http.StatusOK, sendResp.StatusCode)

	var dm struct {
		ConversationID uuid.UUID `json:"conversation_id"`
	}
	require.NoError(t, json.NewDecoder(sendResp.Body).Decode(&dm))
	require.NotEqual(t, uuid.Nil, dm.ConversationID)

	// B marks the conversation as read with a future timestamp to ensure it
	// covers any message whose created_at was set by the DB clock.
	readURL := fmt.Sprintf("%s/api/v1/conversations/%s/read", srv.URL, dm.ConversationID)
	upTo := time.Now().UTC().Add(5 * time.Second)
	readBody := fmt.Sprintf(`{"up_to":%q}`, upTo.Format(time.RFC3339Nano))
	readReq := authedReq(t, "POST", readURL, readBody, cookiesB)
	readResp, err := http.DefaultClient.Do(readReq)
	require.NoError(t, err)
	defer readResp.Body.Close()
	require.Equal(t, http.StatusNoContent, readResp.StatusCode)

	// B lists conversations — unread_count should now be 0.
	listReq := authedReq(t, "GET", srv.URL+"/api/v1/conversations", "", cookiesB)
	listResp, err := http.DefaultClient.Do(listReq)
	require.NoError(t, err)
	defer listResp.Body.Close()
	require.Equal(t, http.StatusOK, listResp.StatusCode)

	var convs []struct {
		ID          uuid.UUID `json:"id"`
		UnreadCount int64     `json:"unread_count"`
	}
	require.NoError(t, json.NewDecoder(listResp.Body).Decode(&convs))
	require.Len(t, convs, 1)
	require.Equal(t, int64(0), convs[0].UnreadCount)
}
