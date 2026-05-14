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
	Runtime   *service.Runtime
	Agent     *service.Agent
}

func newRouter(d Deps) *chi.Mux {
	r := chi.NewRouter()
	r.Use(chimw.Recoverer, chimw.RequestID, chimw.Logger)

	ah := &handler.AuthHandler{Svc: d.Auth}
	wh := &handler.WorkspaceHandler{Svc: d.Workspace, RuntimeSvc: d.Runtime}
	dh := &handler.DaemonHandler{Svc: d.Runtime}
	agh := &handler.AgentHandler{Svc: d.Agent}

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)

		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(d.Auth))
			r.Get("/me", ah.Me)
			r.Post("/workspaces", wh.Create)
			r.Post("/workspaces/{ws_id}/members", wh.AddMember)
			r.Post("/workspaces/{ws_id}/install-tokens", wh.IssueInstallToken)
			r.Post("/workspaces/{ws_id}/agents", agh.Create)
		})
	})

	r.Route("/api/daemon", func(r chi.Router) {
		r.Post("/register", dh.Register)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireRuntime(d.Runtime))
			r.Post("/heartbeat", dh.Heartbeat)
		})
	})
	return r
}
