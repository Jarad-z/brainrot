package middleware

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	authpkg "github.com/zhangtema/brainrot/internal/auth"
	"github.com/zhangtema/brainrot/internal/runscope"
	"github.com/zhangtema/brainrot/internal/service"
)

type ctxKey int

const (
	userKey       ctxKey = 1
	authViaPATKey ctxKey = 2
)

const SessionCookieName = "brainrot_session"

// RequireSession returns a middleware that loads either:
//   - a session token (cookie or Bearer header), or
//   - a Personal Access Token (Bearer header, "brp_" prefix),
//
// resolves it to a User via the auth service, and injects it into ctx.
// Responds 401 if absent or invalid.
//
// The two paths share the User type — handlers don't need to know which
// credential was used. Handlers that must restrict an endpoint to
// session-only auth (e.g. minting new PATs) call IsAuthViaPAT(ctx).
func RequireSession(auth *service.Auth) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tok := ""
			fromHeader := false
			if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
				tok = c.Value
			} else if h := r.Header.Get("Authorization"); len(h) > 7 && h[:7] == "Bearer " {
				tok = h[7:]
				fromHeader = true
			}
			if tok == "" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}

			ctx := r.Context()
			viaPAT := false
			var u service.User
			var err error
			if fromHeader && authpkg.LooksLikePAT(tok) {
				u, err = auth.ValidatePAT(ctx, tok)
				viaPAT = true
			} else {
				u, err = auth.ValidateSession(ctx, tok)
			}
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			ctx = context.WithValue(ctx, userKey, u)
			if viaPAT {
				ctx = context.WithValue(ctx, authViaPATKey, true)
				if u.RunProjectID != nil {
					ctx = runscope.WithProject(ctx, *u.RunProjectID)
				}
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// IsAuthViaPAT reports whether the current request was authenticated with a
// PAT (true) vs a browser session (false). Handlers that need session-only
// auth (e.g. POST /auth/tokens — PATs must not mint PATs) use this to gate.
func IsAuthViaPAT(ctx context.Context) bool {
	v, _ := ctx.Value(authViaPATKey).(bool)
	return v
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
