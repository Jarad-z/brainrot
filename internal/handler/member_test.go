//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestMembers_ListUpdateRemove(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "om@x", "O", "pwpw1234")
	editor, _ := authSvc.Register(ctx, "em@x", "E", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "memh")
	require.NoError(t, wsSvc.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	mh := &handler.MemberHandler{Svc: wsSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Get("/api/v1/workspaces/{ws_id}/members", mh.List)
		r.Patch("/api/v1/workspaces/{ws_id}/members/{user_id}", mh.UpdateRole)
		r.Delete("/api/v1/workspaces/{ws_id}/members/{user_id}", mh.Remove)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "om@x", "pwpw1234")

	// List
	req, _ := http.NewRequest("GET", srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/members", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, _ := http.DefaultClient.Do(req)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var body []map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&body))
	require.Len(t, body, 2)

	// Update role
	preq, _ := http.NewRequest("PATCH",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/members/"+editor.ID.String(),
		strings.NewReader(`{"role":"viewer"}`))
	preq.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		preq.AddCookie(c)
	}
	presp, _ := http.DefaultClient.Do(preq)
	defer presp.Body.Close()
	require.Equal(t, http.StatusNoContent, presp.StatusCode)

	// Remove
	dreq, _ := http.NewRequest("DELETE",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/members/"+editor.ID.String(), nil)
	for _, c := range cookies {
		dreq.AddCookie(c)
	}
	dresp, _ := http.DefaultClient.Do(dreq)
	defer dresp.Body.Close()
	require.Equal(t, http.StatusNoContent, dresp.StatusCode)
	_ = dbgen.ListMembersRow{}
}

func TestMember_Leave_EditorReturns204(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, err := authSvc.Register(ctx, "leave-h-o@x", "O", "pwpw1234")
	require.NoError(t, err)
	editor, err := authSvc.Register(ctx, "leave-h-e@x", "E", "pwpw1234")
	require.NoError(t, err)
	w, err := wsSvc.Create(ctx, owner.ID, "W", "leave-h-editor")
	require.NoError(t, err)
	require.NoError(t, wsSvc.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	mh := &handler.MemberHandler{Svc: wsSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		// "me" literal registered BEFORE the {user_id} variant
		r.Delete("/api/v1/workspaces/{ws_id}/members/me", mh.Leave)
		r.Delete("/api/v1/workspaces/{ws_id}/members/{user_id}", mh.Remove)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "leave-h-e@x", "pwpw1234")

	req, _ := http.NewRequest("DELETE", srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/members/me", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	_, err = wsSvc.RoleFor(ctx, w.ID, editor.ID)
	require.ErrorIs(t, err, service.ErrNotMember)
}

func TestMember_Leave_LastOwnerReturns409(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, err := authSvc.Register(ctx, "leave-h-solo@x", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := wsSvc.Create(ctx, owner.ID, "W", "leave-h-solo")
	require.NoError(t, err)

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	mh := &handler.MemberHandler{Svc: wsSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Delete("/api/v1/workspaces/{ws_id}/members/me", mh.Leave)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "leave-h-solo@x", "pwpw1234")

	req, _ := http.NewRequest("DELETE", srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/members/me", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusConflict, resp.StatusCode)

	// Verify still owner.
	role, err := wsSvc.RoleFor(ctx, w.ID, owner.ID)
	require.NoError(t, err)
	require.Equal(t, service.RoleOwner, role)
}
