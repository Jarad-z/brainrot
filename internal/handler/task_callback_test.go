//go:build integration

package handler_test

import (
	"context"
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

// buildCallbackRouter wires the auth + task routes needed to drive
// POST /tasks/{task_id}/callback through the real HTTP adapter.
func buildCallbackRouter(authS *service.Auth, tkS *service.Task) *chi.Mux {
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authS}
	th := &handler.TaskHandler{Svc: tkS}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Post("/api/v1/tasks/{task_id}/callback", th.Callback)
	})
	return r
}

// postCallback issues an authenticated POST to the callback endpoint and
// returns the response status code.
func postCallback(t *testing.T, srv *httptest.Server, cookies []*http.Cookie, taskID string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/tasks/"+taskID+"/callback", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	return resp.StatusCode
}

// TestTask_CallbackHandler_StatusCodes exercises the manual-callback HTTP
// adapter (CB-6): success → 204, bad uuid → 400, viewer caller → 403, and the
// no-terminal-run path → 400. The pre-fix handler collapsed every service error
// (including the typed ErrForbidden from requireRole) to 400, masking RBAC
// denials; this test pins the 403 discrimination so it cannot regress silently.
func TestTask_CallbackHandler_StatusCodes(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	runS := service.NewRun(pool, q)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "cb-h-o@x", "O", "pwpw1234")
	require.NoError(t, err)
	viewer, err := authS.Register(ctx, "cb-h-v@x", "V", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "cb-h")
	require.NoError(t, err)
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "worker", Name: "W",
	})
	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)

	srv := httptest.NewServer(buildCallbackRouter(authS, tkS))
	t.Cleanup(srv.Close)
	ownerCookies := loginCookies(t, srv, "cb-h-o@x", "pwpw1234")
	viewerCookies := loginCookies(t, srv, "cb-h-v@x", "pwpw1234")

	// Bad uuid → 400 (the handler's uuid.Parse guard, before any service call).
	require.Equal(t, http.StatusBadRequest,
		postCallback(t, srv, ownerCookies, "not-a-uuid"),
		"malformed task_id must return 400")

	// A sub-card with no completed run → service returns "no completed run on this
	// card" (untyped), which stays 400.
	subNoRun, err := tkS.Create(ctx, owner.ID, p.ID, "SubNoRun", "", 0)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest,
		postCallback(t, srv, ownerCookies, subNoRun.ID.String()),
		"no-terminal-run must return 400")

	// Build a sub-card with a completed run so the callback can succeed.
	sub, err := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)
	require.NoError(t, err)
	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	_, err = runS.AppendAgentMessage(ctx, rt.ID, runs[0].RunID, 1, map[string]any{
		"type":    "assistant_text",
		"payload": `{"text":"all done"}`,
	})
	require.NoError(t, err)
	require.NoError(t, runS.Complete(ctx, rt.ID, runs[0].RunID, "done", "", ""))

	// Viewer caller → 403 (requireRole(owner/editor) inside FireManualCallback
	// returns ErrForbidden; pre-fix this collapsed to 400).
	require.Equal(t, http.StatusForbidden,
		postCallback(t, srv, viewerCookies, sub.ID.String()),
		"viewer caller must return 403, not 400")

	// Owner caller on a sub-card with a completed run → 204.
	require.Equal(t, http.StatusNoContent,
		postCallback(t, srv, ownerCookies, sub.ID.String()),
		"successful manual callback must return 204")
}
