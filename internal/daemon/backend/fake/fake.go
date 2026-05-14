package fake

import (
	"context"
	"time"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

type Fake struct {
	script []backend.Event
}

func New(script []backend.Event) *Fake { return &Fake{script: script} }

func (f *Fake) Execute(ctx context.Context, workdir string, task backend.Task, onEvent func(backend.Event)) error {
	for _, ev := range f.script {
		if ev.DelayMs > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(ev.DelayMs) * time.Millisecond):
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		onEvent(ev)
	}
	return nil
}

func (f *Fake) WriteApproval(string, backend.ApprovalDecision) {}
