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
	Marketplace         *service.Marketplace
	Plugin              *service.PluginService
	ProjectMarketplace  *service.ProjectMarketplace
	BrowserHub          *realtime.Hub
	DaemonHub           *daemonws.Hub
	OnCancelRun         func(runtimeID, runID uuid.UUID)
	OnWakeup            func(runtimeID uuid.UUID)
	// SecureCookies drives the Secure attribute on the session cookie (SEC-3).
	SecureCookies bool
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

	ah := &handler.AuthHandler{Svc: d.Auth, SecureCookies: d.SecureCookies}
	wh := &handler.WorkspaceHandler{Svc: d.Workspace, RuntimeSvc: d.Runtime}
	dh := &handler.DaemonHandler{Svc: d.Runtime, Run: d.Run, Artifact: d.Artifact, Approval: d.Approval}
	aph := &handler.ApprovalHandler{Svc: d.Approval}
	agh := &handler.AgentHandler{Svc: d.Agent}
	ph := &handler.ProjectHandler{Svc: d.Project}
	th := &handler.TaskHandler{Svc: d.Task, OnCancel: d.OnCancelRun}
	mh := &handler.MessageHandler{Svc: d.Message, OnWakeup: d.OnWakeup}
	asth := &handler.AssetHandler{Svc: d.Asset}
	arth := &handler.ArtifactHandler{Svc: d.Artifact}
	gh := &handler.GapHandler{Pool: d.Pool, WS: d.Workspace}
	fh := &handler.FriendHandler{Svc: d.Friend}
	ch := &handler.ConversationHandler{Svc: d.Conversation}
	ih := &handler.InvitationHandler{Svc: d.WorkspaceInvitation}
	mph := &handler.MarketplaceHandler{Svc: d.Marketplace}
	ath := &handler.AuthTokenHandler{Svc: d.Auth}
	plh := &handler.PluginHandler{Svc: d.Plugin}
	pmph := &handler.ProjectMarketplaceHandler{Svc: d.ProjectMarketplace}

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)

		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(d.Auth))
			r.Get("/me", ah.Me)
			r.Get("/me/pending-approvals", gh.MyPendingApprovals)

			// Personal Access Tokens (PATs) — session-only via IsAuthViaPAT guard
			// inside the handler. CLI uses these tokens for subsequent requests.
			r.Post("/auth/tokens", ath.Create)
			r.Get("/auth/tokens", ath.List)
			r.Delete("/auth/tokens/{id}", ath.Revoke)

			r.Get("/workspaces", wh.List)
			r.Post("/workspaces", wh.Create)
			r.Get("/workspaces/{ws_id}", wh.Get)
			r.Patch("/workspaces/{ws_id}", wh.Patch)
			r.Post("/workspaces/{ws_id}/members", wh.AddMember)
			r.Get("/workspaces/{ws_id}/members", (&handler.MemberHandler{Svc: d.Workspace}).List)
			r.Patch("/workspaces/{ws_id}/members/{user_id}", (&handler.MemberHandler{Svc: d.Workspace}).UpdateRole)
			r.Delete("/workspaces/{ws_id}/members/me", (&handler.MemberHandler{Svc: d.Workspace}).Leave)
			r.Delete("/workspaces/{ws_id}/members/{user_id}", (&handler.MemberHandler{Svc: d.Workspace}).Remove)

			// Users / friends / DMs
			r.Post("/users/search", fh.Search)

			r.Get("/friends", fh.List)
			r.Get("/friends/requests", fh.ListRequests)
			r.Post("/friends/requests", fh.SendRequest)
			r.Patch("/friends/requests/{from_user_id}", fh.DecideRequest)
			r.Delete("/friends/{user_id}", fh.Remove)
			r.Post("/friends/{user_id}/block", fh.Block)
			r.Delete("/friends/{user_id}/block", fh.Unblock)
			r.Get("/friends/blocked", fh.ListBlocked)

			// Workspace invitations v2
			r.Post("/workspaces/{ws_id}/invitations", ih.Create)
			r.Get("/workspaces/{ws_id}/invitations", ih.ListForWorkspace)
			r.Delete("/workspaces/{ws_id}/invitations/{inv_id}", ih.Revoke)
			r.Get("/invitations", ih.ListIncoming)
			r.Patch("/invitations/{inv_id}", ih.Decide)

			// Direct messages
			r.Get("/conversations", ch.List)
			r.Post("/conversations", ch.Send)
			r.Get("/conversations/{conv_id}/messages", ch.GetMessages)
			r.Post("/conversations/{conv_id}/read", ch.MarkRead)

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
				r.Get("/projects/{project_id}/assets/{asset_id}", asth.Download)
			r.Get("/tasks/{task_id}", th.Get)
			r.Patch("/tasks/{task_id}", th.Patch)
			r.Post("/tasks/{task_id}/cancel-run", th.CancelRun)
			r.Post("/tasks/{task_id}/callback", th.Callback)
			r.Get("/tasks/{task_id}/messages", gh.ListTaskMessagesPaged)
			r.Post("/tasks/{task_id}/messages", mh.Append)
			r.Get("/tasks/{task_id}/artifacts", gh.ListTaskArtifacts)
			r.Patch("/artifacts/{artifact_id}", arth.PatchExcluded)
			// gap-31 raw-byte endpoints: any workspace member can stream an
			// artifact's / asset's bytes for inline preview (image/PDF). Served
			// via http.ServeContent → Range + conditional requests. The asset
			// blob reuses the existing Download handler (asset_id-only lookup);
			// the legacy /projects/{pid}/assets/{aid} route above is kept for
			// the desktop shell.
			r.Get("/artifacts/{artifact_id}/blob", arth.Download)
			r.Get("/assets/{asset_id}/blob", asth.Download)
			r.Get("/tasks/{task_id}/runs", (&handler.RunsHandler{Svc: d.Run, Gap: gh}).List)
			r.Get("/tasks/{task_id}/approvals", gh.ListTaskApprovals)
			r.Post("/projects/{project_id}/assets", asth.Upload)
				r.Delete("/projects/{project_id}/assets/{asset_id}", asth.Delete)
			r.Post("/approvals/{approval_id}/decide", aph.Decide)

			// Agent marketplace
			// Agent publish/unpublish (per-agent control)
			r.Patch("/agents/{agent_id}/publish", mph.Publish)
			r.Patch("/agents/{agent_id}/unpublish", mph.Unpublish)

			// Marketplace browse (any logged-in user)
			r.Get("/marketplace/agents", mph.Search)
			r.Get("/marketplace/agents/{agent_id}", mph.Get)

			// Per-workspace installs
			r.Post("/workspaces/{ws_id}/agent-installs", mph.Install)
			r.Get("/workspaces/{ws_id}/agent-installs", mph.ListInstalls)
			r.Delete("/workspaces/{ws_id}/agent-installs/{install_id}", mph.Uninstall)

			// Plugin system (additive overlay on top of agent intrinsics).
			//   - Author side: push / version / publish / unpublish
			//   - Browse:      /marketplace/plugins
			//   - Consumer:    workspace install + agent attach
			r.Post("/workspaces/{ws_id}/plugins", plh.Push)
			r.Get("/workspaces/{ws_id}/plugins", plh.ListByOwner)
			r.Get("/plugins/{plugin_id}", plh.Get)
			r.Get("/plugins/{plugin_id}/versions", plh.ListVersions)
			r.Get("/plugins/{plugin_id}/versions/{ver_id}/download", plh.DownloadVersion)
			r.Patch("/plugins/{plugin_id}/publish", plh.Publish)
			r.Patch("/plugins/{plugin_id}/unpublish", plh.Unpublish)
			r.Get("/marketplace/plugins", plh.Search)
			r.Post("/workspaces/{ws_id}/plugin-installs", plh.Install)
			r.Get("/workspaces/{ws_id}/plugin-installs", plh.ListInstalls)
			r.Delete("/workspaces/{ws_id}/plugin-installs/{install_id}", plh.Uninstall)
			r.Post("/agents/{agent_id}/plugins", plh.Attach)
			r.Get("/agents/{agent_id}/plugins", plh.ListAgentPlugins)
			r.Patch("/agents/{agent_id}/plugins/{install_id}", plh.SetAttachmentEnabled)
			r.Delete("/agents/{agent_id}/plugins/{install_id}", plh.Detach)

			// Project template marketplace
			r.Post("/projects/{project_id}/publish", pmph.Publish)
			r.Post("/templates/{template_id}/versions", pmph.PushVersion)
			r.Patch("/templates/{template_id}/visibility", pmph.SetVisibility)
			r.Get("/workspaces/{ws_id}/templates", pmph.ListByWorkspace)
			r.Get("/marketplace/projects", pmph.Search)
			r.Get("/marketplace/projects/{template_id}", pmph.Get)
			r.Post("/workspaces/{ws_id}/project-forks", pmph.Fork)
		})
	})

	bwsh := &handler.BrowserWSHandler{Hub: d.BrowserHub, AllowedOrigins: handler.BrowserWSOrigins()}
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
			r.Get("/projects/{project_id}/assets/{asset_id}", asth.DaemonDownload)
			r.Get("/artifacts/{artifact_id}", arth.DaemonDownload)
			r.Get("/plugins/{ver_id}/blob", plh.DaemonDownload)
		})
	})
	return r
}
