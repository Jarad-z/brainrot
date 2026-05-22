package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/zhangtema/brainrot/internal/daemon"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	claudebackend "github.com/zhangtema/brainrot/internal/daemon/backend/claude"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
)

func main() {
	var (
		cfgPath         = flag.String("config", defaultCfgPath(), "config path")
		registerTok     = flag.String("register", "", "register with install token")
		registerURL     = flag.String("server", "", "server URL (for register only)")
		registerName    = flag.String("name", "default", "runtime name (for register only)")
		registerWorkdir = flag.String("workdir-root", "", "workdir root override (for register only; defaults to ~/.brainrot/workspaces)")
	)
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *registerTok != "" {
		if *registerURL == "" {
			log.Fatal("--server required with --register")
		}
		if err := daemon.Register(ctx, *cfgPath, *registerURL, *registerTok, *registerName, *registerWorkdir); err != nil {
			log.Fatalf("register: %v", err)
		}
		log.Printf("registered; wrote %s", *cfgPath)
		return
	}

	cfg, err := daemon.LoadConfig(*cfgPath)
	if err != nil {
		log.Fatalf("config: %v (run with --register to set up)", err)
	}

	realClaude, claudeErr := claudebackend.New()
	useFake := claudeErr != nil
	if useFake {
		log.Printf("claude CLI not found; using fake backend (set CLAUDE on PATH for real)")
	}
	factory := func(bt backend.Task) backend.Backend {
		if useFake {
			return fake.New([]backend.Event{
				{Type: "system", Payload: []byte(`{"session_id":"fake_sess"}`)},
				{Type: "assistant_text", Payload: []byte(`{"text":"(fake) ok"}`)},
			})
		}
		return realClaude
	}

	d, err := daemon.New(cfg, factory)
	if err != nil {
		log.Fatalf("daemon: %v", err)
	}
	if err := d.Run(ctx); err != nil {
		log.Fatalf("run: %v", err)
	}
}

func defaultCfgPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".brainrot", "daemon.yaml")
}
