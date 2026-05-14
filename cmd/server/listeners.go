package main

import (
	"context"

	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
)

// runRealtimeListener subscribes to events.Bus and fans events into realtime.Hub.
// Lives for the lifetime of ctx; the hub goroutine exits when bus closes the chan.
func runRealtimeListener(ctx context.Context, bus *events.Bus, hub *realtime.Hub) {
	stop := make(chan struct{})
	go func() { <-ctx.Done(); close(stop) }()
	ch := bus.Subscribe(stop)
	go func() {
		for ev := range ch {
			hub.Broadcast(ev)
		}
	}()
}
