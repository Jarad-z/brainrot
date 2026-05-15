package middleware

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/service"
)

type ctxKey int

const userKey ctxKey = 1

const SessionCookieName = "brainrot_session"

// RequireSession returns a middleware that loads the session cookie,
// resolves it to a User via the auth service, and injects it into ctx.
// Responds 401 if absent or invalid.
func RequireSession(auth *service.Auth) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := ""
			if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
				tok = c.Value
			} else if h := r.Header.Get("Authorization"); len(h) > 7 && h[:7] == "Bearer " {
				tok = h[7:]
			}
			if tok == "" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			u, err := auth.ValidateSession(r.Context(), tok)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userKey, u)))
		})
	}
}

// UserFromCtx returns the User injected by RequireSession.
func UserFromCtx(ctx context.Context) (service.User, error) {
	u, ok := ctx.Value(userKey).(service.User)
	if !ok {
		return service.User{}, errors.New("middleware: no user in context")
	}
	return u, nil
}

// MustUserID panics if no user in ctx — use only after RequireSession.
func MustUserID(ctx context.Context) uuid.UUID {
	u, err := UserFromCtx(ctx)
	if err != nil {
		panic(err)
	}
	return u.ID
}
