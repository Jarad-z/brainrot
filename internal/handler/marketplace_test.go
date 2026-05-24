//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// buildMarketplaceRouter wires the routes that Task 7 will move into router.go.
// We replicate them here so the handler can be exercised in isolation —
// matches the buildFriendRouter pattern in friend_test.go.
func buildMarketplaceRouter(authS *service.Auth, agh *handler.AgentHandler, mh *handler.MarketplaceHandler) *chi.Mux {
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authS}
	r.Post("/api/v1/auth/register", ah.Register)
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		// Agent list (refactored to AgentRefView).
		r.Get("/api/v1/workspaces/{ws_id}/agents", agh.List)
		// Marketplace endpoints.
		r.Patch("/api/v1/agents/{agent_id}/publish", mh.Publish)
		r.Patch("/api/v1/agents/{agent_id}/unpublish", mh.Unpublish)
		r.Get("/api/v1/marketplace/agents", mh.Search)
		r.Get("/api/v1/marketplace/agents/{agent_id}", mh.Get)
		r.Post("/api/v1/workspaces/{ws_id}/agent-installs", mh.Install)
		r.Get("/api/v1/workspaces/{ws_id}/agent-installs", mh.ListInstalls)
		r.Delete("/api/v1/workspaces/{ws_id}/agent-installs/{install_id}", mh.Uninstall)
	})
	return r
}

// Tests below build state inline (no shared fixture struct) so each test
// reads top-to-bottom without indirection.

// TestMarketplaceHandler_PublishThenSearch covers the happy path:
//   alice creates + publishes -> public search returns the agent ->
//   detail GET returns it -> unpublish removes it from search.
func TestMarketplaceHandler_PublishThenSearch(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	mpS := service.NewMarketplace(pool, q, bus, wsS, agS)
	ctx := context.Background()

	alice, _ := authS.Register(ctx, "alice@mh", "Alice", "pwpw1234")
	wsA, _ := wsS.Create(ctx, alice.ID, "WS A", "alice-ws")
	tok, _, _ := rtS.IssueInstallToken(ctx, wsA.ID, alice.ID, time.Minute)
	rtA, _, _ := rtS.Register(ctx, tok, "alice-host", "linux", "amd64", "M")
	ag, err := agS.Create(ctx, alice.ID, service.AgentInput{
		WorkspaceID: wsA.ID, RuntimeID: rtA.ID,
		Handle: "reviewer", Name: "Reviewer", Description: "strict reviewer",
	})
	require.NoError(t, err)

	agh := &handler.AgentHandler{Svc: agS}
	mh := &handler.MarketplaceHandler{Svc: mpS}
	srv := httptest.NewServer(buildMarketplaceRouter(authS, agh, mh))
	t.Cleanup(srv.Close)
	aliceCookies := loginCookies(t, srv, "alice@mh", "pwpw1234")

	// 1. PATCH /agents/{id}/publish — alice publishes her own agent.
	descBody := `{"description":"polished marketplace blurb"}`
	pubReq := authedReq(t, "PATCH",
		srv.URL+"/api/v1/agents/"+ag.ID.String()+"/publish",
		descBody, aliceCookies)
	pubResp, err := http.DefaultClient.Do(pubReq)
	require.NoError(t, err)
	defer pubResp.Body.Close()
	require.Equal(t, http.StatusNoContent, pubResp.StatusCode)

	// 2. GET /marketplace/agents — agent shows up in search.
	srchReq := authedReq(t, "GET", srv.URL+"/api/v1/marketplace/agents", "", aliceCookies)
	srchResp, err := http.DefaultClient.Do(srchReq)
	require.NoError(t, err)
	defer srchResp.Body.Close()
	require.Equal(t, http.StatusOK, srchResp.StatusCode)
	var hits []map[string]any
	require.NoError(t, json.NewDecoder(srchResp.Body).Decode(&hits))
	require.Len(t, hits, 1)
	require.Equal(t, ag.ID.String(), hits[0]["id"])
	require.Equal(t, "polished marketplace blurb", hits[0]["description"])

	// 3. GET /marketplace/agents/{id} — detail view.
	detReq := authedReq(t, "GET",
		srv.URL+"/api/v1/marketplace/agents/"+ag.ID.String(), "", aliceCookies)
	detResp, err := http.DefaultClient.Do(detReq)
	require.NoError(t, err)
	defer detResp.Body.Close()
	require.Equal(t, http.StatusOK, detResp.StatusCode)

	// 4. PATCH /agents/{id}/unpublish — agent disappears from search.
	unpReq := authedReq(t, "PATCH",
		srv.URL+"/api/v1/agents/"+ag.ID.String()+"/unpublish", "", aliceCookies)
	unpResp, err := http.DefaultClient.Do(unpReq)
	require.NoError(t, err)
	defer unpResp.Body.Close()
	require.Equal(t, http.StatusNoContent, unpResp.StatusCode)

	srchReq2 := authedReq(t, "GET", srv.URL+"/api/v1/marketplace/agents", "", aliceCookies)
	srchResp2, err := http.DefaultClient.Do(srchReq2)
	require.NoError(t, err)
	defer srchResp2.Body.Close()
	var hits2 []map[string]any
	require.NoError(t, json.NewDecoder(srchResp2.Body).Decode(&hits2))
	require.Len(t, hits2, 0)
}

// TestMarketplaceHandler_InstallHandleConflict409 covers:
//   - bob installs alice's published agent into wsB (success)
//   - bob tries to install a second public agent with an alias that clashes
//     with the first install's handle → 409 handle_conflict.
func TestMarketplaceHandler_InstallHandleConflict409(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	mpS := service.NewMarketplace(pool, q, bus, wsS, agS)
	ctx := context.Background()

	// Alice: publisher of two agents, "reviewer" and "writer".
	alice, _ := authS.Register(ctx, "alice@hc", "Alice", "pwpw1234")
	wsA, _ := wsS.Create(ctx, alice.ID, "WS A", "alice-hc")
	tokA, _, _ := rtS.IssueInstallToken(ctx, wsA.ID, alice.ID, time.Minute)
	rtA, _, _ := rtS.Register(ctx, tokA, "alice-host", "linux", "amd64", "M")
	agReviewer, _ := agS.Create(ctx, alice.ID, service.AgentInput{
		WorkspaceID: wsA.ID, RuntimeID: rtA.ID, Handle: "reviewer", Name: "Reviewer",
	})
	agWriter, _ := agS.Create(ctx, alice.ID, service.AgentInput{
		WorkspaceID: wsA.ID, RuntimeID: rtA.ID, Handle: "writer", Name: "Writer",
	})
	require.NoError(t, mpS.PublishAgent(ctx, agReviewer.ID, alice.ID, nil))
	require.NoError(t, mpS.PublishAgent(ctx, agWriter.ID, alice.ID, nil))

	// Bob: installer with his own workspace.
	bob, _ := authS.Register(ctx, "bob@hc", "Bob", "pwpw1234")
	wsB, _ := wsS.Create(ctx, bob.ID, "WS B", "bob-hc")

	agh := &handler.AgentHandler{Svc: agS}
	mh := &handler.MarketplaceHandler{Svc: mpS}
	srv := httptest.NewServer(buildMarketplaceRouter(authS, agh, mh))
	t.Cleanup(srv.Close)
	bobCookies := loginCookies(t, srv, "bob@hc", "pwpw1234")

	// 1. Bob installs "reviewer" into wsB (no alias → effective handle "reviewer").
	installURL := srv.URL + "/api/v1/workspaces/" + wsB.ID.String() + "/agent-installs"
	body1, _ := json.Marshal(map[string]any{"source_agent_id": agReviewer.ID.String()})
	req1 := authedReq(t, "POST", installURL, string(body1), bobCookies)
	resp1, err := http.DefaultClient.Do(req1)
	require.NoError(t, err)
	defer resp1.Body.Close()
	require.Equal(t, http.StatusNoContent, resp1.StatusCode,
		"install reviewer should succeed; body=%s", readAll(t, resp1.Body))

	// 2. Bob installs "writer" with alias "reviewer" → 409 handle_conflict.
	alias := "reviewer"
	body2, _ := json.Marshal(map[string]any{
		"source_agent_id": agWriter.ID.String(),
		"alias_handle":    alias,
	})
	req2 := authedReq(t, "POST", installURL, string(body2), bobCookies)
	resp2, err := http.DefaultClient.Do(req2)
	require.NoError(t, err)
	defer resp2.Body.Close()
	require.Equal(t, http.StatusConflict, resp2.StatusCode)
	require.Contains(t, readAll(t, resp2.Body), "handle_conflict")

	// 3. List installs → should contain exactly the one successful install.
	listReq := authedReq(t, "GET", installURL, "", bobCookies)
	listResp, err := http.DefaultClient.Do(listReq)
	require.NoError(t, err)
	defer listResp.Body.Close()
	require.Equal(t, http.StatusOK, listResp.StatusCode)
	var installs []map[string]any
	require.NoError(t, json.NewDecoder(listResp.Body).Decode(&installs))
	require.Len(t, installs, 1)
	require.Equal(t, "reviewer", installs[0]["effective_handle"])
}

// TestAgentList_ReturnsAgentRefView verifies the refactored List endpoint:
//   - own agent appears with is_installed=false and effective_handle=handle
//   - installed agent appears with is_installed=true and effective_handle=alias
//   - install_id is present on the installed row
func TestAgentList_ReturnsAgentRefView(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	mpS := service.NewMarketplace(pool, q, bus, wsS, agS)
	ctx := context.Background()

	// Alice publishes "shared"; Bob has his own "local" agent and installs
	// alice's "shared" under alias "borrowed".
	alice, _ := authS.Register(ctx, "alice@lv", "Alice", "pwpw1234")
	wsAlice, _ := wsS.Create(ctx, alice.ID, "Alice WS", "alice-lv")
	tokA, _, _ := rtS.IssueInstallToken(ctx, wsAlice.ID, alice.ID, time.Minute)
	rtA, _, _ := rtS.Register(ctx, tokA, "alice-host", "linux", "amd64", "M")
	shared, _ := agS.Create(ctx, alice.ID, service.AgentInput{
		WorkspaceID: wsAlice.ID, RuntimeID: rtA.ID,
		Handle: "shared", Name: "Shared",
	})
	require.NoError(t, mpS.PublishAgent(ctx, shared.ID, alice.ID, nil))

	bob, _ := authS.Register(ctx, "bob@lv", "Bob", "pwpw1234")
	wsBob, _ := wsS.Create(ctx, bob.ID, "Bob WS", "bob-lv")
	tokB, _, _ := rtS.IssueInstallToken(ctx, wsBob.ID, bob.ID, time.Minute)
	rtB, _, _ := rtS.Register(ctx, tokB, "bob-host", "linux", "amd64", "M")
	_, err := agS.Create(ctx, bob.ID, service.AgentInput{
		WorkspaceID: wsBob.ID, RuntimeID: rtB.ID,
		Handle: "local", Name: "Local",
	})
	require.NoError(t, err)
	alias := "borrowed"
	require.NoError(t, mpS.InstallAgent(ctx, shared.ID, wsBob.ID, &alias, bob.ID))

	agh := &handler.AgentHandler{Svc: agS}
	mh := &handler.MarketplaceHandler{Svc: mpS}
	srv := httptest.NewServer(buildMarketplaceRouter(authS, agh, mh))
	t.Cleanup(srv.Close)
	bobCookies := loginCookies(t, srv, "bob@lv", "pwpw1234")

	req := authedReq(t, "GET",
		srv.URL+"/api/v1/workspaces/"+wsBob.ID.String()+"/agents", "", bobCookies)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var rows []map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&rows))
	require.Len(t, rows, 2)

	// Build handle → row map for order-independent assertions.
	byHandle := make(map[string]map[string]any, len(rows))
	for _, r := range rows {
		eh, _ := r["effective_handle"].(string)
		byHandle[eh] = r
	}

	own := byHandle["local"]
	require.NotNil(t, own, "own agent 'local' missing from list")
	require.Equal(t, false, own["is_installed"])
	require.Equal(t, "local", own["effective_handle"])
	require.Nil(t, own["install_id"])

	inst := byHandle["borrowed"]
	require.NotNil(t, inst, "installed agent under alias 'borrowed' missing")
	require.Equal(t, true, inst["is_installed"])
	require.Equal(t, "borrowed", inst["effective_handle"])
	require.NotEmpty(t, inst["install_id"], "install_id should be set on installed row")
	// publisher_workspace_id should be alice's, workspace_id should be bob's (target).
	require.Equal(t, wsAlice.ID.String(), inst["publisher_workspace_id"])
	require.Equal(t, wsBob.ID.String(), inst["workspace_id"])
}

// readAll consumes and returns the body — used so we can include the error
// text in require.Contains assertions.
func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	return string(b)
}

