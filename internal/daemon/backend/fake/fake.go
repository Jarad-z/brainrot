package fake

import (
	"context"
	"sync"
	"time"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

type ApprovalCall struct {
	ApprovalID string
	Decision   string
}

type ApprovalRecorder struct {
	mu  sync.Mutex
	Got []ApprovalCall
}

type Fake struct {
	script      []backend.Event
	approvalRec *ApprovalRecorder
}

func New(script []backend.Event) *Fake { return &Fake{script: script} }

func (f *Fake) WithApprovalRecorder() *ApprovalRecorder {
	rec := &ApprovalRecorder{}
	f.approvalRec = rec
	return rec
}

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

func (f *Fake) WriteApproval(id string, dec backend.ApprovalDecision) {
	if f.approvalRec == nil {
		return
	}
	f.approvalRec.mu.Lock()
	defer f.approvalRec.mu.Unlock()
	f.approvalRec.Got = append(f.approvalRec.Got, ApprovalCall{ApprovalID: id, Decision: string(dec)})
}
