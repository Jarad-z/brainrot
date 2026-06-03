package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/daemonws"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/pkg/db"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		url = "postgres://brainrot:brainrot_dev@localhost:5433/brainrot?sslmode=disable"
	}
	pool, err := db.Connect(ctx, url)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	defer pool.Close()

	blobDir := os.Getenv("BLOB_DIR")
	if blobDir == "" {
		home, _ := os.UserHomeDir()
		blobDir = filepath.Join(home, ".brainrot", "blobs")
	}
	bs, err := blob.NewLocalFS(blobDir)
	if err != nil {
		log.Fatalf("blob: %v", err)
	}

	bus := events.NewBus()
	rtHub := realtime.NewHub()
	dHub := daemonws.NewHub()
	notifier := daemonws.Notifier{Hub: dHub}
	runRealtimeListener(ctx, bus, rtHub)

	q := dbgen.New(pool)
	wsSvc := service.NewWorkspace(pool, q)
	authSvc := service.NewAuth(pool, q)
	rtSvc := service.NewRuntime(pool, q).WithWorkspace(wsSvc).WithAuth(authSvc)
	agSvc := service.NewAgent(pool, q, wsSvc)
	pjSvc := service.NewProject(pool, q, wsSvc)
	tkSvc := service.NewTask(pool, q, wsSvc, pjSvc).WithBus(bus)
	msgSvc := service.NewMessage(pool, q, wsSvc, agSvc).WithBus(bus)
	asSvc := service.NewAsset(pool, q, wsSvc, pjSvc, bs).WithBus(bus)
	runSvc := service.NewRun(pool, q).WithBus(bus)
	artSvc := service.NewArtifact(pool, q, bs).WithBus(bus)
	apSvc := service.NewApproval(pool, q).WithBus(bus).WithNotifier(&notifier).WithWorkspace(wsSvc)
	frSvc := service.NewFriend(pool, q, bus)
	convSvc := service.NewConversation(pool, q, bus, frSvc)
	wiSvc := service.NewWorkspaceInvitation(pool, q, bus, wsSvc, frSvc)
	mpSvc := service.NewMarketplace(pool, q, bus, wsSvc, agSvc)
	plgSvc := service.NewPluginService(pool, q, bs, wsSvc)
	pmSvc := service.NewProjectMarketplace(pool, q, bus, wsSvc, agSvc, pjSvc)
	sweeper := service.NewSweeper(pool, q, bus, &notifier, apSvc)
	go sweeper.Run(ctx)

	deps := Deps{
		Pool:                pool,
		Auth:                authSvc,
		SecureCookies:       secureCookiesFromEnv(),
		Workspace:           wsSvc,
		Runtime:             rtSvc,
		Agent:               agSvc,
		Project:             pjSvc,
		Task:                tkSvc,
		Message:             msgSvc,
		Asset:               asSvc,
		Run:                 runSvc,
		Artifact:            artSvc,
		Approval:            apSvc,
		Friend:              frSvc,
		Conversation:        convSvc,
		WorkspaceInvitation: wiSvc,
		Marketplace:         mpSvc,
		Plugin:              plgSvc,
		ProjectMarketplace:  pmSvc,
		BrowserHub:          rtHub,
		DaemonHub:           dHub,
		OnWakeup:            notifier.Wakeup,
		OnCancelRun:         notifier.CancelRun,
	}

	srv := &http.Server{
		Addr:    ":8080",
		Handler: corsWrap(newRouter(deps)),
	}
	go func() {
		log.Printf("server listening on %s", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

// secureCookiesFromEnv decides whether the session cookie carries the Secure
// attribute (SEC-3). It defaults to true — secure-by-default — so any real
// (non-loopback) deployment refuses to send the session token over a plaintext
// or downgraded connection. The server terminates no TLS itself and MUST sit
// behind HTTPS in production (reverse proxy); see docs/ARCHITECTURE.md.
//
// Local plaintext-HTTP dev (the desktop/dev-proxy stack on localhost) must opt
// out with SESSION_COOKIE_SECURE=false, otherwise browsers drop the Secure
// cookie over http:// and every authed request 401s.
func secureCookiesFromEnv() bool {
	v := os.Getenv("SESSION_COOKIE_SECURE")
	if v == "" {
		return true
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		log.Fatalf("SESSION_COOKIE_SECURE: invalid bool %q: %v", v, err)
	}
	return b
}
