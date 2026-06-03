package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/daemon/backend/fake"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

func TestToBackendHistory(t *testing.T) {
	in := []protocol.HistoryMessage{
		{Role: "user", Author: "alice", Content: "hi"},
		{Role: "agent", Author: "bot", Content: "hello"},
	}
	got := toBackendHistory(in)
	want := []backend.HistoryMessage{
		{Role: "user", Content: "hi"},
		{Role: "agent", Content: "hello"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("toBackendHistory mismatch:\n got=%#v\nwant=%#v", got, want)
	}
}

func TestToBackendHistory_Nil(t *testing.T) {
	if got := toBackendHistory(nil); got != nil {
		t.Fatalf("nil in should produce nil out, got %v", got)
	}
}

func TestToBackendHistory_Empty(t *testing.T) {
	got := toBackendHistory([]protocol.HistoryMessage{})
	if len(got) != 0 {
		t.Fatalf("empty in should produce empty/nil out, got %v", got)
	}
}

// errBackend is a backend.Backend that returns a fixed error from Execute
// regardless of context state — used to exercise the err→"failed" branch of
// handleTask with a live (non-canceled) context. The fake backend can't do
// this: it only ever returns nil or ctx.Err().
type errBackend struct{ err error }

func (b errBackend) Execute(ctx context.Context, workdir string, task backend.Task, onEvent func(backend.Event)) error {
	return b.err
}
func (b errBackend) WriteApproval(approvalID string, decision backend.ApprovalDecision) {}

// recordingTransport captures the JSON body of every POST to a daemon
// .../complete endpoint and returns 200 for all requests. Using a custom
// RoundTripper (rather than httptest.NewServer) lets us record the Complete
// call even on the canceled path: handleTask passes the run's canceled ctx to
// Client.Complete, and http.Client.Do still invokes the transport (the ctx
// short-circuit only fires while waiting on the network, not before a
// non-blocking RoundTrip). See runner.go handleTask.
type recordingTransport struct {
	mu        sync.Mutex
	completes []protocol.CompleteReq
}

func (rt *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil && bytes.HasSuffix([]byte(req.URL.Path), []byte("/complete")) {
		raw, _ := io.ReadAll(req.Body)
		var cr protocol.CompleteReq
		if err := json.Unmarshal(raw, &cr); err == nil {
			rt.mu.Lock()
			rt.completes = append(rt.completes, cr)
			rt.mu.Unlock()
		}
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       http.NoBody,
		Header:     make(http.Header),
		Request:    req,
	}, nil
}

func (rt *recordingTransport) lastComplete(t *testing.T) protocol.CompleteReq {
	t.Helper()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if len(rt.completes) != 1 {
		t.Fatalf("expected exactly 1 Complete call, got %d: %+v", len(rt.completes), rt.completes)
	}
	return rt.completes[0]
}

// newHandleTaskDaemon wires a Daemon with a recording HTTP transport and the
// supplied backend so handleTask can run end-to-end without a real server or
// claude CLI. The returned transport collects the /complete request bodies.
func newHandleTaskDaemon(t *testing.T, b backend.Backend) (*Daemon, *recordingTransport) {
	t.Helper()
	d, root := newTestDaemon(t)
	rt := &recordingTransport{}
	d.Client = &Client{
		BaseURL:   "http://test.invalid",
		RuntimeID: uuid.New(),
		Secret:    "secret",
		HTTP:      &http.Client{Transport: rt},
	}
	d.BackendFactory = func(backend.Task) backend.Backend { return b }
	d.DeadLetter = NewDeadLetter(root + "/dead-letter")
	return d, rt
}

func newClaimedTask() protocol.ClaimedTask {
	return protocol.ClaimedTask{
		RunID:       uuid.New(),
		TaskCardID:  uuid.New(),
		WorkspaceID: uuid.New(),
		ProjectID:   uuid.New(),
		AgentSnapshot: protocol.AgentSnapshot{
			ID:     uuid.New(),
			Handle: "tester",
			Name:   "Tester",
		},
	}
}

// TestHandleTask_DoneOnSuccess: backend returns nil with a live ctx →
// Complete is called with status=done and no error string.
func TestHandleTask_DoneOnSuccess(t *testing.T) {
	d, rt := newHandleTaskDaemon(t, fake.New(nil))
	d.handleTask(context.Background(), newClaimedTask())

	got := rt.lastComplete(t)
	if got.Status != "done" {
		t.Fatalf("status: got %q want %q", got.Status, "done")
	}
	if got.Error != "" {
		t.Fatalf("error: got %q want empty", got.Error)
	}
}

// TestHandleTask_FailedOnError: backend returns an error with a live ctx →
// Complete is called with status=failed and the error string set.
func TestHandleTask_FailedOnError(t *testing.T) {
	d, rt := newHandleTaskDaemon(t, errBackend{err: errors.New("boom from backend")})
	d.handleTask(context.Background(), newClaimedTask())

	got := rt.lastComplete(t)
	if got.Status != "failed" {
		t.Fatalf("status: got %q want %q", got.Status, "failed")
	}
	if got.Error != "boom from backend" {
		t.Fatalf("error: got %q want %q", got.Error, "boom from backend")
	}
}

// TestHandleTask_CanceledOnContextCancel: the run's context is canceled while
// the backend is still executing → Execute returns ctx.Err(), and handleTask
// discriminates ctx.Err()!=nil as status=canceled (NOT failed) with no error
// string. The backend script carries a delay so the cancel lands mid-Execute.
func TestHandleTask_CanceledOnContextCancel(t *testing.T) {
	d, rt := newHandleTaskDaemon(t, fake.New([]backend.Event{
		{Type: "assistant_text", Payload: json.RawMessage(`{"text":"hi"}`), DelayMs: 5000},
	}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // canceled before Execute reaches the delayed event

	d.handleTask(ctx, newClaimedTask())

	got := rt.lastComplete(t)
	if got.Status != "canceled" {
		t.Fatalf("status: got %q want %q", got.Status, "canceled")
	}
	if got.Error != "" {
		t.Fatalf("error: got %q want empty (canceled is not a failure)", got.Error)
	}
}
