//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestMessages_ListReturnsDecodedContent(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	pjSvc := service.NewProject(pool, q, wsSvc)
	tkSvc := service.NewTask(pool, q, wsSvc, pjSvc)
	msgSvc := service.NewMessage(pool, q, wsSvc, agSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "m")
	p, _ := pjSvc.Create(ctx, owner.ID, w.ID, "P", "scope")
	tc, _ := tkSvc.Create(ctx, owner.ID, p.ID, "card", "todo", 0)
	_, _, err := msgSvc.AppendUser(ctx, owner.ID, tc.ID, "hello world", nil)
	require.NoError(t, err)

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	mh := &handler.MessageHandler{Svc: msgSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/tasks/{task_id}/messages", mh.List)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "o@m", "pwpw1234")

	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/tasks/"+tc.ID.String()+"/messages", nil)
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
	content, ok := body[0]["content"].(map[string]any)
	require.True(t, ok, "content should be an object, got %T", body[0]["content"])
	require.Equal(t, "hello world", content["text"])
	_, ok = body[0]["metadata"].(map[string]any)
	require.True(t, ok, "metadata should be an object, got %T", body[0]["metadata"])
}
