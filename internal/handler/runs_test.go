//go:build integration

package handler_test

import (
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

func TestTasks_ListRuns(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	pjSvc := service.NewProject(pool, q, wsSvc)
	tkSvc := service.NewTask(pool, q, wsSvc, pjSvc)
	msgSvc := service.NewMessage(pool, q, wsSvc, agSvc)
	runSvc := service.NewRun(pool, q)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@r", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "rl")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w", Name: "W",
	})
	p, _ := pjSvc.Create(ctx, owner.ID, w.ID, "P", "rl-scope")
	tc, _ := tkSvc.Create(ctx, owner.ID, p.ID, "card", "todo", 0)
	_, _, err := msgSvc.AppendUser(ctx, owner.ID, tc.ID, "@w hi", []string{ag.ID.String()})
	require.NoError(t, err)

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	gh := &handler.GapHandler{Pool: pool, WS: wsSvc}
	rh := &handler.RunsHandler{Svc: runSvc, Gap: gh}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/tasks/{task_id}/runs", rh.List)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "o@r", "pwpw1234")

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/tasks/"+tc.ID.String()+"/runs", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var body []map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Len(t, body, 1)
	require.Equal(t, ag.ID.String(), body[0]["agent_id"])
	require.Equal(t, "pending", body[0]["status"])

	// Security: agent_snapshot must NOT appear in the wire response —
	// it embeds CustomEnv (API keys) and is for daemon eyes only.
	_, hasSnap := body[0]["agent_snapshot"]
	require.False(t, hasSnap, "agent_snapshot must not leak to /tasks/{id}/runs")
	_, hasMeta := body[0]["metadata"]
	require.False(t, hasMeta, "run metadata must not leak to /tasks/{id}/runs")
	_ = dbgen.AgentTaskQueue{}
}
