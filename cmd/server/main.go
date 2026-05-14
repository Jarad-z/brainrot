package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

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

	q := dbgen.New(pool)
	wsSvc := service.NewWorkspace(pool, q)
	deps := Deps{
		Auth:      service.NewAuth(pool, q),
		Workspace: wsSvc,
		Runtime:   service.NewRuntime(pool, q),
		Agent:     service.NewAgent(pool, q, wsSvc),
	}

	srv := &http.Server{
		Addr:              ":8080",
		Handler:           newRouter(deps),
		ReadHeaderTimeout: 10 * time.Second,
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
