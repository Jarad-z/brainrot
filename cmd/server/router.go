package main

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
	"github.com/zhangtema/brainrot/internal/service"
)

type Deps struct {
	Pool                *pgxpool.Pool
	Auth                *service.Auth
	Workspace           *service.Workspace
	Runtime             *service.Runtime
	Agent               *service.Agent
	Project             *service.Project
	Task                *service.Task
	Message             *service.Message
	Asset               *service.Asset
	Run                 *service.Run
	Artifact            *service.Artifact
	Approval            *service.Approval
	Friend              *service.Friend
	Conversation        *service.Conversation
	WorkspaceInvitation *service.WorkspaceInvitation
	BrowserHub          *realtime.Hub
	DaemonHub           *daemonws.Hub
	OnCancelRun         func(runtimeID, runID uuid.UUID)
	OnWakeup            func(runtimeID uuid.UUID)
}

func corsWrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "http://localhost:3000")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func newRouter(d Deps) *chi.Mux {
	r := chi.NewRouter()
	r.Use(chimw.Recoverer, chimw.RequestID, chimw.Logger)

	ah := &handler.AuthHandler{Svc: d.Auth}
	wh := &handler.WorkspaceHandler{Svc: d.Workspace, RuntimeSvc: d.Runtime}
	dh := &handler.DaemonHandler{Svc: d.Runtime, Run: d.Run, Artifact: d.Artifact, Approval: d.Approval}
	aph := &handler.ApprovalHandler{Svc: d.Approval}
	agh := &handler.AgentHandler{Svc: d.Agent}
	ph := &handler.ProjectHandler{Svc: d.Project}
	th := &handler.TaskHandler{Svc: d.Task, OnCancel: d.OnCancelRun}
	mh := &handler.MessageHandler{Svc: d.Message, OnWakeup: d.OnWakeup}
	asth := &handler.AssetHandler{Svc: d.Asset}
	gh := &handler.GapHandler{Pool: d.Pool, WS: d.Workspace}

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)

		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(d.Auth))
			r.Get("/me", ah.Me)
			r.Get("/me/pending-approvals", gh.MyPendingApprovals)
			r.Get("/workspaces", wh.List)
			r.Post("/workspaces", wh.Create)
			r.Get("/workspaces/{ws_id}", wh.Get)
			r.Patch("/workspaces/{ws_id}", wh.Patch)
			r.Post("/workspaces/{ws_id}/members", wh.AddMember)
			r.Get("/workspaces/{ws_id}/members", (&handler.MemberHandler{Svc: d.Workspace}).List)
			r.Patch("/workspaces/{ws_id}/members/{user_id}", (&handler.MemberHandler{Svc: d.Workspace}).UpdateRole)
			r.Delete("/workspaces/{ws_id}/members/me", (&handler.MemberHandler{Svc: d.Workspace}).Leave)
			r.Delete("/workspaces/{ws_id}/members/{user_id}", (&handler.MemberHandler{Svc: d.Workspace}).Remove)
			// Invitation routes disabled — handler rewritten in Task 21 to use
			// service.WorkspaceInvitation; Deps needs WorkspaceInvitation wired
			// (Task 23) before these can be re-registered. See plan for the new
			// route shape: POST/GET on /workspaces/{ws_id}/invitations,
			// DELETE on /workspaces/{ws_id}/invitations/{inv_id},
			// GET on /invitations, PATCH on /invitations/{inv_id}.
			// r.Post("/workspaces/{ws_id}/invitations", (&handler.InvitationHandler{Svc: d.WorkspaceInvitation}).Create)
			r.Post("/workspaces/{ws_id}/install-tokens", wh.IssueInstallToken)
			r.Get("/workspaces/{ws_id}/runtimes", wh.ListRuntimes)
			r.Get("/workspaces/{ws_id}/agents", agh.List)
			r.Post("/workspaces/{ws_id}/agents", agh.Create)
			r.Get("/agents/{agent_id}", agh.Get)
			r.Patch("/agents/{agent_id}", agh.Patch)
			r.Delete("/agents/{agent_id}", agh.Archive)
			r.Post("/workspaces/{ws_id}/projects", ph.Create)
			r.Get("/workspaces/{ws_id}/projects", ph.List)
			r.Get("/workspaces/{ws_id}/approvals", gh.ListWorkspaceApprovals)
			r.Get("/projects/{project_id}", ph.Get)
			r.Post("/projects/{project_id}/tasks", th.Create)
			r.Get("/projects/{project_id}/tasks", th.List)
			r.Get("/projects/{project_id}/assets", asth.List)
			r.Patch("/tasks/{task_id}", th.Patch)
			r.Post("/tasks/{task_id}/cancel-run", th.CancelRun)
			r.Get("/tasks/{task_id}/messages", gh.ListTaskMessagesPaged)
			r.Post("/tasks/{task_id}/messages", mh.Append)
			r.Get("/tasks/{task_id}/artifacts", gh.ListTaskArtifacts)
			r.Patch("/artifacts/{artifact_id}", (&handler.ArtifactHandler{Svc: d.Artifact}).PatchExcluded)
			r.Get("/tasks/{task_id}/runs", (&handler.RunsHandler{Svc: d.Run, Gap: gh}).List)
			r.Get("/tasks/{task_id}/approvals", gh.ListTaskApprovals)
			r.Post("/projects/{project_id}/assets", asth.Upload)
			r.Post("/approvals/{approval_id}/decide", aph.Decide)
		})
	})

	bwsh := &handler.BrowserWSHandler{Hub: d.BrowserHub}
	r.Route("/ws", func(r chi.Router) {
		r.Use(middleware.RequireSession(d.Auth))
		r.Get("/", bwsh.Serve)
	})

	dwsh := &handler.DaemonWSHandler{Hub: d.DaemonHub, Svc: d.Runtime}
	r.Route("/api/daemon", func(r chi.Router) {
		r.Post("/register", dh.Register)
		r.Get("/ws", dwsh.Serve)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireRuntime(d.Runtime))
			r.Post("/heartbeat", dh.Heartbeat)
			r.Post("/claim", dh.Claim)
			r.Post("/runs/{run_id}/messages", dh.Messages)
			r.Post("/runs/{run_id}/complete", dh.Complete)
			r.Post("/runs/{run_id}/artifacts", dh.UploadArtifact)
			r.Post("/runs/{run_id}/approvals", dh.RequestApproval)
		})
	})
	return r
}
