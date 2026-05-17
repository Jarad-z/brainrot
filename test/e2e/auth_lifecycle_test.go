//go:build e2e

package e2e

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestE2E_AuthLifecycle(t *testing.T) {
	h := newHarness(t)
	api := newAPI(t, h)

	// 1. Register fresh user → 201.
	st, body := api.Post("/api/v1/auth/register", map[string]string{
		"email": "auth@e2e.test", "name": "Auth", "password": "pwpw1234",
	})
	require.Equalf(t, 201, st, "register body=%s", string(body))

	// 2. Login → 204, returns a non-empty session token (from cookie).
	resp, body := api.doRaw("POST", "/api/v1/auth/login", map[string]string{
		"email": "auth@e2e.test", "password": "pwpw1234",
	})
	require.Equalf(t, 204, resp.StatusCode, "login body=%s", string(body))
	tok1 := pickSessionCookie(t, resp)
	require.NotEmpty(t, tok1)

	// 3. GET /api/v1/me with token → 200.
	authed := api.WithToken(tok1)
	st, _ = authed.Get("/api/v1/me")
	require.Equal(t, 200, st)

	// 4. GET /api/v1/me WITHOUT a token → 401.
	st, _ = api.Get("/api/v1/me")
	require.Equal(t, 401, st)

	// 5. Logout → 200 or 204.
	st, _ = authed.Post("/api/v1/auth/logout", nil)
	require.Truef(t, st == 200 || st == 204, "logout status=%d", st)

	// 6. GET /api/v1/me with the now-revoked token → 401.
	st, _ = authed.Get("/api/v1/me")
	require.Equal(t, 401, st)

	// 7. Login again with the same credentials → 204, returns a NEW token.
	resp, body = api.doRaw("POST", "/api/v1/auth/login", map[string]string{
		"email": "auth@e2e.test", "password": "pwpw1234",
	})
	require.Equalf(t, 204, resp.StatusCode, "relogin body=%s", string(body))
	tok2 := pickSessionCookie(t, resp)
	require.NotEmpty(t, tok2)
	require.NotEqual(t, tok1, tok2, "re-login must mint a new token")

	// 8. GET /api/v1/me with the new token → 200.
	st, _ = api.WithToken(tok2).Get("/api/v1/me")
	require.Equal(t, 200, st)
}
