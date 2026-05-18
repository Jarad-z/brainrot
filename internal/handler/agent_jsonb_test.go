//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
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

// loginCookies POSTs to /api/v1/auth/login and returns the session cookies.
// Used by handler integration tests to acquire an authenticated client.
func loginCookies(t *testing.T, srv *httptest.Server, email, pw string) []*http.Cookie {
	t.Helper()
	body := strings.NewReader(`{"email":"` + email + `","password":"` + pw + `"}`)
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/auth/login", body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	return resp.Cookies()
}

func TestAgent_ListReturnsDecodedJSONB(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "j@b64", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "b64")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	_, err := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w1", Name: "W",
		CustomEnv:  map[string]string{"ANTHROPIC_API_KEY": "sk-x"},
		CustomArgs: []string{"--verbose"},
		MCPConfig:  map[string]any{"servers": []any{"foo"}},
	})
	require.NoError(t, err)

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	agh := &handler.AgentHandler{Svc: agSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/workspaces/{ws_id}/agents", agh.List)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "j@b64", "pwpw1234")

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/agents", nil)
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
	env, ok := body[0]["custom_env"].(map[string]any)
	require.True(t, ok, "custom_env should be an object, got %T (%v)", body[0]["custom_env"], body[0]["custom_env"])
	require.Equal(t, "sk-x", env["ANTHROPIC_API_KEY"])
	args, ok := body[0]["custom_args"].([]any)
	require.True(t, ok, "custom_args should be an array, got %T", body[0]["custom_args"])
	require.Equal(t, "--verbose", args[0])
}
