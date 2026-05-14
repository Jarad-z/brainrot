package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/service"
)

type rtCtxKey int

const runtimeKey rtCtxKey = 1

type RuntimeIdentity struct {
	ID          uuid.UUID
	WorkspaceID uuid.UUID
}

// RequireRuntime parses Authorization: Bearer <secret>, looks up the runtime
// by ID from the X-Runtime-Id header, and verifies the secret. We use a
// header for ID because the secret alone doesn't identify which runtime.
func RequireRuntime(rt *service.Runtime) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := uuid.Parse(r.Header.Get("X-Runtime-Id"))
			if err != nil {
				http.Error(w, "missing X-Runtime-Id", http.StatusUnauthorized)
				return
			}
			ah := r.Header.Get("Authorization")
			if !strings.HasPrefix(ah, "Bearer ") {
				http.Error(w, "missing Authorization", http.StatusUnauthorized)
				return
			}
			secret := strings.TrimPrefix(ah, "Bearer ")
			if err := rt.VerifySecret(r.Context(), id, secret); err != nil {
				http.Error(w, "invalid runtime credentials", http.StatusUnauthorized)
				return
			}
			row, err := rt.Get(r.Context(), id)
			if err != nil {
				http.Error(w, "unknown runtime", http.StatusUnauthorized)
				return
			}
			ctx := context.WithValue(r.Context(), runtimeKey, RuntimeIdentity{
				ID: id, WorkspaceID: row.WorkspaceID,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func RuntimeFromCtx(ctx context.Context) (RuntimeIdentity, error) {
	v, ok := ctx.Value(runtimeKey).(RuntimeIdentity)
	if !ok {
		return RuntimeIdentity{}, errors.New("middleware: no runtime in ctx")
	}
	return v, nil
}
