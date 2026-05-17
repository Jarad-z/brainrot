//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// scriptReplyOnce: system event + a single assistant_text. Daemon completes with status=done.
func scriptReplyOnce(text string) []backend.Event {
	return []backend.Event{
		{Type: "system", Payload: json.RawMessage(`{"session_id":"sess"}`)},
		{Type: "assistant_text", Payload: mustJSON(map[string]string{"text": text})},
	}
}

// scriptSleepThenReply: system event, then assistant_text after d via DelayMs.
// Useful for cancel/queue tests that need an in-flight run.
func scriptSleepThenReply(d time.Duration, text string) []backend.Event {
	return []backend.Event{
		{Type: "system", Payload: json.RawMessage(`{"session_id":"sess"}`)},
		{Type: "assistant_text", DelayMs: int(d / time.Millisecond), Payload: mustJSON(map[string]string{"text": text})},
	}
}

// scriptRequestApproval: emits a permission_request mid-stream, then continues
// with afterDecided events once the approval is decided (or ctx is canceled,
// in which case the daemon writes ApprovalDenied back to the backend — see
// runner.go handlePermissionRequest).
func scriptRequestApproval(toolName, command string, afterDecided []backend.Event) []backend.Event {
	out := []backend.Event{
		{Type: "system", Payload: json.RawMessage(`{"session_id":"sess"}`)},
		{Type: "permission_request", Payload: mustJSON(map[string]any{
			"tool_name":   toolName,
			"tool_use_id": "tu",
			"input":       map[string]string{"command": command},
		})},
	}
	return append(out, afterDecided...)
}

// errBackend is a Backend wrapper for scripts that must cause the daemon to
// report the run as 'failed'. It plays the script then returns errExecuteFailed.
// The daemon's runner.go (lines 62-70) maps Execute returning a non-nil error
// (with no ctx cancellation) to run status=failed.
type errBackend struct {
	script []backend.Event
	errMsg string
}

var errExecuteFailed = errors.New("script: deliberate failure for e2e")

func (e *errBackend) Execute(ctx context.Context, workdir string, task backend.Task, onEvent func(backend.Event)) error {
	for _, ev := range e.script {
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
	return fmt.Errorf("%w: %s", errExecuteFailed, e.errMsg)
}

func (e *errBackend) WriteApproval(string, backend.ApprovalDecision) {}

// scriptFailFactory returns a BackendFactory that always produces an errBackend.
// Use this with a custom StartDaemon variant or by passing the factory directly
// to daemon.New. Tests that need a failing run construct this and inject it.
func scriptFailFactory(msg string) func(backend.Task) backend.Backend {
	return func(_ backend.Task) backend.Backend {
		return &errBackend{
			script: []backend.Event{
				{Type: "system", Payload: json.RawMessage(`{"session_id":"sess"}`)},
			},
			errMsg: msg,
		}
	}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
