//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/daemon"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// daemonHandle wraps a running daemon with its own cancel and the config path
// so it can be stopped independently and restarted from the same config.
type daemonHandle struct {
	D       *daemon.Daemon
	cfgPath string
	cancel  context.CancelFunc
}

// Stop cancels the daemon's context, causing d.Run to return.
func (h *daemonHandle) Stop() { h.cancel() }

type Harness struct {
	t          *testing.T
	Server     *httptest.Server
	Auth       *service.Auth
	Workspace  *service.Workspace
	Runtime    *service.Runtime
	Agent      *service.Agent
	Project    *service.Project
	Task       *service.Task
	Message    *service.Message
	Asset      *service.Asset
	Run        *service.Run
	Approval   *service.Approval
	Artifact   *service.Artifact
	Bus        *events.Bus
	BrowserHub *realtime.Hub
	DaemonHub  *daemonws.Hub
	BlobStore  blob.BlobStore
	HTTPClient *http.Client
	Daemons    []*daemonHandle
	cancel     context.CancelFunc
}

func newHarness(t *testing.T) *Harness {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	rtHub := realtime.NewHub()
	dHub := daemonws.NewHub()
	notifier := &daemonws.Notifier{Hub: dHub}

	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q).WithWorkspace(wsS)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	msgS := service.NewMessage(pool, q, wsS, agS).WithBus(bus)
	bsStore, _ := blob.NewLocalFS(t.TempDir())
	asS := service.NewAsset(pool, q, wsS, pjS, bsStore).WithBus(bus)
	runS := service.NewRun(pool, q).WithBus(bus)
	apS := service.NewApproval(pool, q).WithBus(bus).WithNotifier(notifier).WithWorkspace(wsS)
	artS := service.NewArtifact(pool, q, bsStore).WithBus(bus)

	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	go func() { <-ctx.Done(); close(stop) }()
	ch := bus.Subscribe(stop)
	go func() {
		for ev := range ch {
			rtHub.Broadcast(ev)
		}
	}()

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authS}
	wh := &handler.WorkspaceHandler{Svc: wsS, RuntimeSvc: rtS}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", ah.Register)
		r.Post("/auth/login", ah.Login)
		r.Post("/auth/logout", ah.Logout)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireSession(authS))
			r.Get("/me", ah.Me)
			r.Get("/workspaces", wh.List)
			r.Post("/workspaces", wh.Create)
			r.Get("/workspaces/{ws_id}", wh.Get)
			r.Patch("/workspaces/{ws_id}", wh.Patch)
			r.Post("/workspaces/{ws_id}/members", wh.AddMember)
			r.Get("/workspaces/{ws_id}/members", (&handler.MemberHandler{Svc: wsS}).List)
			r.Patch("/workspaces/{ws_id}/members/{user_id}", (&handler.MemberHandler{Svc: wsS}).UpdateRole)
			r.Delete("/workspaces/{ws_id}/members/{user_id}", (&handler.MemberHandler{Svc: wsS}).Remove)
			// Invitation route disabled — handler rewritten in Task 21 to use
			// service.WorkspaceInvitation, not service.Workspace. Re-wired in Task 23.
			// r.Post("/workspaces/{ws_id}/invitations", (&handler.InvitationHandler{Svc: wsInvS}).Create)
			r.Post("/workspaces/{ws_id}/install-tokens", wh.IssueInstallToken)
			r.Get("/workspaces/{ws_id}/runtimes", wh.ListRuntimes)
			r.Post("/workspaces/{ws_id}/agents", (&handler.AgentHandler{Svc: agS}).Create)
			r.Get("/workspaces/{ws_id}/agents", (&handler.AgentHandler{Svc: agS}).List)
			r.Get("/agents/{agent_id}", (&handler.AgentHandler{Svc: agS}).Get)
			r.Patch("/agents/{agent_id}", (&handler.AgentHandler{Svc: agS}).Patch)
			r.Delete("/agents/{agent_id}", (&handler.AgentHandler{Svc: agS}).Archive)
			r.Post("/workspaces/{ws_id}/projects", (&handler.ProjectHandler{Svc: pjS}).Create)
			r.Get("/workspaces/{ws_id}/projects", (&handler.ProjectHandler{Svc: pjS}).List)
			r.Post("/projects/{project_id}/tasks", (&handler.TaskHandler{Svc: tkS, OnCancel: notifier.CancelRun}).Create)
			r.Get("/projects/{project_id}/tasks", (&handler.TaskHandler{Svc: tkS}).List)
			r.Patch("/tasks/{task_id}", (&handler.TaskHandler{Svc: tkS}).Patch)
			r.Post("/tasks/{task_id}/cancel-run", (&handler.TaskHandler{Svc: tkS, OnCancel: notifier.CancelRun}).CancelRun)
			r.Post("/projects/{project_id}/assets", (&handler.AssetHandler{Svc: asS}).Upload)
			r.Get("/projects/{project_id}/assets", (&handler.AssetHandler{Svc: asS}).List)
			r.Get("/tasks/{task_id}/messages", (&handler.MessageHandler{Svc: msgS}).List)
			r.Post("/tasks/{task_id}/messages", (&handler.MessageHandler{Svc: msgS, OnWakeup: notifier.Wakeup}).Append)
			r.Post("/approvals/{approval_id}/decide", (&handler.ApprovalHandler{Svc: apS}).Decide)
			gh := &handler.GapHandler{Pool: pool, WS: wsS}
			r.Get("/tasks/{task_id}/runs", (&handler.RunsHandler{Svc: runS, Gap: gh}).List)
		})
	})
	bwsh := &handler.BrowserWSHandler{Hub: rtHub}
	r.Route("/ws", func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Get("/", bwsh.Serve)
	})
	dh := &handler.DaemonHandler{Svc: rtS, Run: runS, Artifact: artS, Approval: apS}
	r.Route("/api/daemon", func(r chi.Router) {
		r.Post("/register", dh.Register)
		dwsh := &handler.DaemonWSHandler{Hub: dHub, Svc: rtS}
		r.Get("/ws", dwsh.Serve)
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireRuntime(rtS))
			r.Post("/heartbeat", dh.Heartbeat)
			r.Post("/claim", dh.Claim)
			r.Post("/runs/{run_id}/messages", dh.Messages)
			r.Post("/runs/{run_id}/complete", dh.Complete)
			r.Post("/runs/{run_id}/approvals", dh.RequestApproval)
			r.Post("/runs/{run_id}/artifacts", dh.UploadArtifact)
		})
	})

	srv := httptest.NewServer(r)

	sw := service.NewSweeper(pool, q, bus, notifier, apS)
	sw.Interval = 100 * time.Millisecond
	go sw.Run(ctx)

	h := &Harness{
		t: t, Server: srv,
		Auth: authS, Workspace: wsS, Runtime: rtS, Agent: agS, Project: pjS,
		Task: tkS, Message: msgS, Asset: asS, Run: runS, Approval: apS, Artifact: artS,
		Bus: bus, BrowserHub: rtHub, DaemonHub: dHub, BlobStore: bsStore,
		HTTPClient: &http.Client{Timeout: 10 * time.Second},
		cancel:     cancel,
	}
	t.Cleanup(func() {
		cancel()
		srv.Close()
	})
	return h
}

func (h *Harness) StartDaemon(ctx context.Context, name string, script []backend.Event, registerToken string) *daemonHandle {
	factory := func(bt backend.Task) backend.Backend { return fake.New(script) }
	return h.StartDaemonWithFactory(ctx, name, factory, registerToken)
}

// StartDaemonWithFactory is like StartDaemon but accepts an explicit backend
// factory instead of constructing a fake.Fake from a script. Used by tests
// that need a backend with non-fake behavior (e.g. returning an error from
// Execute to drive run.failed).
func (h *Harness) StartDaemonWithFactory(ctx context.Context, name string, factory func(backend.Task) backend.Backend, registerToken string) *daemonHandle {
	cfgPath := h.t.TempDir() + "/daemon.yaml"
	require.NoError(h.t, daemon.Register(ctx, cfgPath, h.Server.URL, registerToken, name, ""))
	cfg, err := daemon.LoadConfig(cfgPath)
	require.NoError(h.t, err)
	cfg.PollInterval = 200 * time.Millisecond
	cfg.HeartbeatInterval = 500 * time.Millisecond
	// Pin workdir to t.TempDir() so the disk-space guard does not depend on
	// the user's home-drive free space (CI runners and dev machines may have
	// <5 GB free on the home volume, which would make the daemon heartbeat
	// online=false and stall every test that waits for runtime.Online).
	cfg.WorkdirRoot = h.t.TempDir()
	d, err := daemon.New(cfg, factory)
	require.NoError(h.t, err)
	dctx, dcancel := context.WithCancel(ctx)
	handle := &daemonHandle{D: d, cfgPath: cfgPath, cancel: dcancel}
	h.Daemons = append(h.Daemons, handle)
	go d.Run(dctx)
	return handle
}

// RestartDaemon loads the saved config from prev and starts a fresh daemon
// using it. The previous daemon must already be stopped (via prev.Stop()).
// Returns a new handle backed by the same runtime registration.
func (h *Harness) RestartDaemon(ctx context.Context, prev *daemonHandle, script []backend.Event) *daemonHandle {
	cfg, err := daemon.LoadConfig(prev.cfgPath)
	require.NoError(h.t, err)
	cfg.PollInterval = 200 * time.Millisecond
	cfg.HeartbeatInterval = 500 * time.Millisecond
	cfg.WorkdirRoot = h.t.TempDir() // fresh workdir for the new process
	factory := func(bt backend.Task) backend.Backend { return fake.New(script) }
	d, err := daemon.New(cfg, factory)
	require.NoError(h.t, err)
	dctx, dcancel := context.WithCancel(ctx)
	handle := &daemonHandle{D: d, cfgPath: prev.cfgPath, cancel: dcancel}
	h.Daemons = append(h.Daemons, handle)
	go d.Run(dctx)
	return handle
}

func mustUUID(s string) uuid.UUID {
	id, _ := uuid.Parse(s)
	return id
}
