//go:build integration

package handler_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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

// buildFriendRouter constructs an httptest-ready chi router wired with
// AuthHandler and FriendHandler at the routes defined in the Task 23 spec.
func buildFriendRouter(authS *service.Auth, fh *handler.FriendHandler) *chi.Mux {
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authS}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(authS))
			r.Post("/users/search", fh.Search)
			r.Get("/friends", fh.List)
			r.Get("/friends/requests", fh.ListRequests)
			r.Post("/friends/requests", fh.SendRequest)
			r.Patch("/friends/requests/{from_user_id}", fh.DecideRequest)
			r.Delete("/friends/{user_id}", fh.Remove)
			r.Post("/friends/{user_id}/block", fh.Block)
			r.Delete("/friends/{user_id}/block", fh.Unblock)
			r.Get("/friends/blocked", fh.ListBlocked)
		})
	})
	return r
}

// registerViaHTTP POSTs to /api/v1/auth/register and returns the new user's ID.
func registerViaHTTP(t *testing.T, srv *httptest.Server, email, name, pw string) uuid.UUID {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"email": email, "name": name, "password": pw})
	resp, err := http.DefaultClient.Post(srv.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	var out struct {
		ID uuid.UUID `json:"id"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.NotEqual(t, uuid.Nil, out.ID)
	return out.ID
}

// authedReq creates a request with the given session cookies attached.
func authedReq(t *testing.T, method, url, body string, cookies []*http.Cookie) *http.Request {
	t.Helper()
	var bodyReader *strings.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	} else {
		bodyReader = strings.NewReader("")
	}
	req, err := http.NewRequest(method, url, bodyReader)
	require.NoError(t, err)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	return req
}

// TestFriendHandler_SearchUnknownEmail404 verifies that searching for an email
// that doesn't exist returns 404 with body "user_not_found".
func TestFriendHandler_SearchUnknownEmail404(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	bus := events.NewBus()
	friendS := service.NewFriend(pool, q, bus)
	fh := &handler.FriendHandler{Svc: friendS}

	srv := httptest.NewServer(buildFriendRouter(authS, fh))
	t.Cleanup(srv.Close)

	// Register a user so we have a valid session.
	_ = registerViaHTTP(t, srv, "searcher@x", "Searcher", "pwpw1234")
	cookies := loginCookies(t, srv, "searcher@x", "pwpw1234")

	req := authedReq(t, "POST", srv.URL+"/api/v1/users/search",
		`{"email":"nobody@nowhere.invalid"}`, cookies)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusNotFound, resp.StatusCode)
	bodyBytes, _ := io.ReadAll(resp.Body)
	require.Contains(t, string(bodyBytes), "user_not_found")
}

// TestFriendHandler_SendRequest_Self400 verifies that sending a friend request
// to yourself returns 400 with body "self_target".
func TestFriendHandler_SendRequest_Self400(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	bus := events.NewBus()
	friendS := service.NewFriend(pool, q, bus)
	fh := &handler.FriendHandler{Svc: friendS}

	srv := httptest.NewServer(buildFriendRouter(authS, fh))
	t.Cleanup(srv.Close)

	userID := registerViaHTTP(t, srv, "self@x", "Self", "pwpw1234")
	cookies := loginCookies(t, srv, "self@x", "pwpw1234")

	body, _ := json.Marshal(map[string]string{"to_user_id": userID.String()})
	req := authedReq(t, "POST", srv.URL+"/api/v1/friends/requests", string(body), cookies)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	bodyBytes, _ := io.ReadAll(resp.Body)
	require.Contains(t, string(bodyBytes), "self_target")
}

// TestFriendHandler_FullHandshake exercises the complete request → accept → list
// flow for two users A and B.
func TestFriendHandler_FullHandshake(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	bus := events.NewBus()
	friendS := service.NewFriend(pool, q, bus)
	fh := &handler.FriendHandler{Svc: friendS}

	srv := httptest.NewServer(buildFriendRouter(authS, fh))
	t.Cleanup(srv.Close)

	// Register A and B.
	aID := registerViaHTTP(t, srv, "alice@x", "Alice", "pwpw1234")
	_ = registerViaHTTP(t, srv, "bob@x", "Bob", "pwpw1234")
	cookiesA := loginCookies(t, srv, "alice@x", "pwpw1234")
	cookiesB := loginCookies(t, srv, "bob@x", "pwpw1234")

	// A sends friend request to B.
	searchReq := authedReq(t, "POST", srv.URL+"/api/v1/users/search",
		`{"email":"bob@x"}`, cookiesA)
	searchResp, err := http.DefaultClient.Do(searchReq)
	require.NoError(t, err)
	defer searchResp.Body.Close()
	require.Equal(t, http.StatusOK, searchResp.StatusCode)
	var bobSummary struct {
		ID uuid.UUID `json:"id"`
	}
	require.NoError(t, json.NewDecoder(searchResp.Body).Decode(&bobSummary))
	require.NotEqual(t, uuid.Nil, bobSummary.ID)

	sendBody, _ := json.Marshal(map[string]string{"to_user_id": bobSummary.ID.String()})
	sendReq := authedReq(t, "POST", srv.URL+"/api/v1/friends/requests", string(sendBody), cookiesA)
	sendResp, err := http.DefaultClient.Do(sendReq)
	require.NoError(t, err)
	defer sendResp.Body.Close()
	require.Equal(t, http.StatusNoContent, sendResp.StatusCode)

	// B lists pending requests — should see A's request.
	listReqReq := authedReq(t, "GET", srv.URL+"/api/v1/friends/requests", "", cookiesB)
	listReqResp, err := http.DefaultClient.Do(listReqReq)
	require.NoError(t, err)
	defer listReqResp.Body.Close()
	require.Equal(t, http.StatusOK, listReqResp.StatusCode)
	var requests []map[string]any
	require.NoError(t, json.NewDecoder(listReqResp.Body).Decode(&requests))
	require.Len(t, requests, 1)

	// B accepts the request from A.
	acceptBody := `{"action":"accept"}`
	acceptReq := authedReq(t, "PATCH",
		srv.URL+"/api/v1/friends/requests/"+aID.String(), acceptBody, cookiesB)
	acceptResp, err := http.DefaultClient.Do(acceptReq)
	require.NoError(t, err)
	defer acceptResp.Body.Close()
	require.Equal(t, http.StatusNoContent, acceptResp.StatusCode)

	// A's friend list should now contain B.
	listAReq := authedReq(t, "GET", srv.URL+"/api/v1/friends", "", cookiesA)
	listAResp, err := http.DefaultClient.Do(listAReq)
	require.NoError(t, err)
	defer listAResp.Body.Close()
	require.Equal(t, http.StatusOK, listAResp.StatusCode)
	var friendsA []map[string]any
	require.NoError(t, json.NewDecoder(listAResp.Body).Decode(&friendsA))
	require.Len(t, friendsA, 1)
	require.Equal(t, bobSummary.ID.String(), friendsA[0]["id"])

	// B's friend list should now contain A.
	listBReq := authedReq(t, "GET", srv.URL+"/api/v1/friends", "", cookiesB)
	listBResp, err := http.DefaultClient.Do(listBReq)
	require.NoError(t, err)
	defer listBResp.Body.Close()
	require.Equal(t, http.StatusOK, listBResp.StatusCode)
	var friendsB []map[string]any
	require.NoError(t, json.NewDecoder(listBResp.Body).Decode(&friendsB))
	require.Len(t, friendsB, 1)
	require.Equal(t, aID.String(), friendsB[0]["id"])
}

// TestFriendHandler_UnblockIdempotent verifies that DELETE /friends/{user_id}/block
// against a user that was never blocked succeeds with 204 (silent no-op).
func TestFriendHandler_UnblockIdempotent(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	bus := events.NewBus()
	friendS := service.NewFriend(pool, q, bus)
	fh := &handler.FriendHandler{Svc: friendS}

	srv := httptest.NewServer(buildFriendRouter(authS, fh))
	t.Cleanup(srv.Close)

	_ = registerViaHTTP(t, srv, "unblocker@x", "Unblocker", "pwpw1234")
	stranger := registerViaHTTP(t, srv, "stranger@x", "Stranger", "pwpw1234")
	cookies := loginCookies(t, srv, "unblocker@x", "pwpw1234")

	// DELETE block against a user that was never blocked — should be 204.
	req := authedReq(t, "DELETE",
		srv.URL+"/api/v1/friends/"+stranger.String()+"/block", "", cookies)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
}
