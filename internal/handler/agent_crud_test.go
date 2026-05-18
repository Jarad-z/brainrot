//go:build integration

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestAgent_GetAndPatch(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@gp", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "gp")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w1", Name: "Writer",
	})

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	agh := &handler.AgentHandler{Svc: agSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/agents/{agent_id}", agh.Get)
		r.Patch("/api/v1/agents/{agent_id}", agh.Patch)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "o@gp", "pwpw1234")

	// GET
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/agents/"+ag.ID.String(), nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var got map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&got))
	require.Equal(t, "Writer", got["name"])

	// PATCH
	patchBody := `{"name":"Renamed","instructions":"be terse","custom_env":{"ANTHROPIC_API_KEY":"sk-y"},"custom_args":[],"mcp_config":{}}`
	preq, _ := http.NewRequest("PATCH", srv.URL+"/api/v1/agents/"+ag.ID.String(), bytes.NewReader([]byte(patchBody)))
	preq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		preq.AddCookie(c)
	}
	presp, err := http.DefaultClient.Do(preq)
	require.NoError(t, err)
	defer presp.Body.Close()
	require.Equal(t, http.StatusOK, presp.StatusCode)
	var updated map[string]any
	require.NoError(t, json.NewDecoder(presp.Body).Decode(&updated))
	require.Equal(t, "Renamed", updated["name"])
	env := updated["custom_env"].(map[string]any)
	require.Equal(t, "sk-y", env["ANTHROPIC_API_KEY"])
	_ = dbgen.Agent{}
}
