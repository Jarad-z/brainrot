package events_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
)

func TestBus_FanoutToMultipleSubscribers(t *testing.T) {
	b := events.NewBus()
	var wg sync.WaitGroup
	wg.Add(2)
	got := make(chan string, 2)
	stop := make(chan struct{})

	subA := b.Subscribe(stop)
	subB := b.Subscribe(stop)

	go func() { defer wg.Done(); ev := <-subA; got <- ev.Type }()
	go func() { defer wg.Done(); ev := <-subB; got <- ev.Type }()

	b.Publish(events.Event{Type: "task.created"})

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("subscribers did not receive")
	}
	close(stop)
	require.Len(t, got, 2)
}

func TestBus_UnsubscribeStopsDelivery(t *testing.T) {
	b := events.NewBus()
	stop := make(chan struct{})
	ch := b.Subscribe(stop)
	close(stop)
	time.Sleep(20 * time.Millisecond)
	b.Publish(events.Event{Type: "task.created"})
	select {
	case _, ok := <-ch:
		require.False(t, ok, "channel should be closed, not deliver")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestBus_SlowConsumerDoesNotBlock(t *testing.T) {
	b := events.NewBus()
	stop := make(chan struct{})
	defer close(stop)
	_ = b.Subscribe(stop) // never read

	for i := 0; i < 1000; i++ {
		b.Publish(events.Event{Type: "x"})
	}
}
