package events

import "sync"

// Bus is an in-process fan-out pub/sub. It is best-effort: slow consumers
// drop events rather than block the publisher. This is intentional — back
// pressure on the bus would couple all browsers + the daemon hub to the
// slowest WebSocket on the system.
type Bus struct {
	mu   sync.RWMutex
	subs []chan Event
}

func NewBus() *Bus { return &Bus{} }

// Subscribe returns a buffered channel; closing stop cleans up the subscription.
func (b *Bus) Subscribe(stop <-chan struct{}) <-chan Event {
	ch := make(chan Event, 64)
	b.mu.Lock()
	b.subs = append(b.subs, ch)
	b.mu.Unlock()

	go func() {
		<-stop
		b.mu.Lock()
		for i, c := range b.subs {
			if c == ch {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				break
			}
		}
		b.mu.Unlock()
		close(ch)
	}()
	return ch
}

// Publish fans out best-effort. Slow consumers drop events.
func (b *Bus) Publish(ev Event) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, c := range b.subs {
		select {
		case c <- ev:
		default:
		}
	}
}
