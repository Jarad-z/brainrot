//go:build integration

package handler_test

import (
	"context"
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

func TestInvitations_InviteAndUnknown(t *testing.T) {
	t.Skip("legacy InviteByEmail tests — replaced in Task 21 (new friend-gated invitation handler)")
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "ih-o@x", "O", "pwpw1234")
	target, _ := authSvc.Register(ctx, "ih-t@x", "T", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "ih")

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	ih := &handler.InvitationHandler{Svc: wsSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Post("/api/v1/workspaces/{ws_id}/invitations", ih.Invite)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "ih-o@x", "pwpw1234")

	// Existing user → 204 + actually added
	req, _ := http.NewRequest("POST",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/invitations",
		strings.NewReader(`{"email":"ih-t@x","role":"editor"}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, _ := http.DefaultClient.Do(req)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	role, err := wsSvc.RoleFor(ctx, w.ID, target.ID)
	require.NoError(t, err)
	require.Equal(t, service.RoleEditor, role)

	// Unknown email → 404
	req2, _ := http.NewRequest("POST",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/invitations",
		strings.NewReader(`{"email":"ghost@nowhere","role":"editor"}`))
	req2.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req2.AddCookie(c)
	}
	resp2, _ := http.DefaultClient.Do(req2)
	defer resp2.Body.Close()
	require.Equal(t, http.StatusNotFound, resp2.StatusCode)

	// Re-invite same user → 409 Conflict, not 400 with raw PG message.
	req3, _ := http.NewRequest("POST",
		srv.URL+"/api/v1/workspaces/"+w.ID.String()+"/invitations",
		strings.NewReader(`{"email":"ih-t@x","role":"editor"}`))
	req3.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req3.AddCookie(c)
	}
	resp3, _ := http.DefaultClient.Do(req3)
	defer resp3.Body.Close()
	require.Equal(t, http.StatusConflict, resp3.StatusCode)
	_ = dbgen.Workspace{}
}
