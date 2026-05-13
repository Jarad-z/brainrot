package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintln(os.Stdout, "brainrot-server: starting (stub)")
	<-ctx.Done()
	fmt.Fprintln(os.Stdout, "brainrot-server: shutting down")
}
