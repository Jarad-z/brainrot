// Package runscope carries the per-run agent project scope on a context.
// Set by handler middleware after a project-scoped PAT authenticates; read by
// the service layer to confine an agent run's writes to its own project.
// It lives in its own package (not handler/middleware) so the service layer
// can read the scope without importing handler code (which would be a cycle).
package runscope

import (
	"context"

	"github.com/google/uuid"
)

type ctxKey int

const projectKey ctxKey = 1

// WithProject returns a context carrying the project a per-run agent token is
// confined to.
func WithProject(ctx context.Context, projectID uuid.UUID) context.Context {
	return context.WithValue(ctx, projectKey, projectID)
}

// Project returns the run's confined project and true when the request was
// authenticated with a per-run agent PAT scoped to a project. Returns
// (uuid.Nil, false) for human sessions and unscoped PATs — those are NOT
// project-confined and keep workspace-RBAC-only behavior.
func Project(ctx context.Context) (uuid.UUID, bool) {
	v, ok := ctx.Value(projectKey).(uuid.UUID)
	return v, ok
}
