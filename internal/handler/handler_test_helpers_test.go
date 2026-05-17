//go:build integration

package handler_test

import (
	"github.com/go-chi/chi/v5"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

func buildRouterForTest(auth *service.Auth, ws *service.Workspace) *chi.Mux {
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: auth}
	wh := &handler.WorkspaceHandler{Svc: ws}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(auth))
			r.Get("/me", ah.Me)
			r.Get("/workspaces", wh.List)
			r.Post("/workspaces", wh.Create)
			r.Post("/workspaces/{ws_id}/members", wh.AddMember)
		})
	})
	return r
}
