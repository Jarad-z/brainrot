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

func TestMyPendingApprovals_ReturnsBareArray(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	ctx := context.Background()

	_, _ = authSvc.Register(ctx, "p@a", "P", "pwpw1234")

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	gh := &handler.GapHandler{Pool: pool, WS: wsSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/me/pending-approvals", gh.MyPendingApprovals)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "p@a", "pwpw1234")

	// Default: bare array
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/me/pending-approvals", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	var arr []any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&arr), "default response must be a bare JSON array")
	require.Len(t, arr, 0)

	// count_only=1: still wrapped object
	req2, _ := http.NewRequest("GET", srv.URL+"/api/v1/me/pending-approvals?count_only=1", nil)
	for _, c := range cookies {
		req2.AddCookie(c)
	}
	resp2, err := http.DefaultClient.Do(req2)
	require.NoError(t, err)
	defer resp2.Body.Close()
	var obj map[string]any
	require.NoError(t, json.NewDecoder(resp2.Body).Decode(&obj))
	require.Equal(t, float64(0), obj["count"])
	_ = dbgen.Message{}
}
