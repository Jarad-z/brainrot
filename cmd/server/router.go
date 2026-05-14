package main

import (
	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type Deps struct {
	Auth      *service.Auth
	Workspace *service.Workspace
}

func newRouter(d Deps) *chi.Mux {
	r := chi.NewRouter()
	r.Use(chimw.Recoverer, chimw.RequestID, chimw.Logger)

	ah := &handler.AuthHandler{Svc: d.Auth}
	wh := &handler.WorkspaceHandler{Svc: d.Workspace}

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)

		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(d.Auth))
			r.Get("/me", ah.Me)
			r.Post("/workspaces", wh.Create)
			r.Post("/workspaces/{ws_id}/members", wh.AddMember)
		})
	})
	return r
}
