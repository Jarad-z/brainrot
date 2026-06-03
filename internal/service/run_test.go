package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestRunComplete_RejectsInvalidStatus pins the status-validation branch of
// Run.Complete (run.go:88-90). This guard runs *before* any DB access, so the
// branch is exercisable under -short with nil dependencies — no Postgres needed.
//
// This is a TEST-1 unit test: the documented -short gate otherwise exercises
// zero service business logic (every behavioral service test is //go:build
// integration). A regression that accepted an arbitrary status string here
// would let the daemon write any value into agent_task_queue.status and fire
// promoteQueued / RunCompleted / the cross-card callback on a bogus terminal
// state. The valid statuses are deliberately not asserted here because, once
// past validation, Complete reaches s.q (a concrete *dbgen.Queries) and there
// is no injectable seam to stub it without a DB; those paths are covered by the
// integration suite.
func TestRunComplete_RejectsInvalidStatus(t *testing.T) {
	// Zero-value Run: pool/q/bus are nil. The invalid-status branch returns
	// before any of them is dereferenced, so this stays a pure unit test.
	s := &Run{}

	for _, status := range []string{"", "DONE", "completed", "pending", "running", "queued", "cancelled"} {
		err := s.Complete(context.Background(), uuid.New(), uuid.New(), status, "", "")
		require.Error(t, err, "status %q must be rejected", status)
		require.EqualError(t, err, "invalid status", "status %q", status)
	}
}
