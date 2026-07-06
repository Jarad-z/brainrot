package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/zhangtema/brainrot/internal/handler/middleware"
)

// TestSessionCookie_SecureFollowsConfig pins SEC-3: the session cookie's Secure
// attribute is driven by config, while the other hardening attributes
// (HttpOnly, SameSite=Lax, Path=/) are always present regardless of config.
func TestSessionCookie_SecureFollowsConfig(t *testing.T) {
	for _, secure := range []bool{true, false} {
		c := sessionCookie("tok", time.Unix(100, 0), secure)
		if c.Secure != secure {
			t.Fatalf("Secure=%v: got cookie.Secure=%v, want %v", secure, c.Secure, secure)
		}
		if !c.HttpOnly {
			t.Fatalf("Secure=%v: HttpOnly must always be true", secure)
		}
		if c.SameSite != http.SameSiteLaxMode {
			t.Fatalf("Secure=%v: SameSite must be Lax, got %v", secure, c.SameSite)
		}
		if c.Path != "/" {
			t.Fatalf("Secure=%v: Path must be /, got %q", secure, c.Path)
		}
		if c.Name != middleware.SessionCookieName {
			t.Fatalf("Secure=%v: Name=%q, want %q", secure, c.Name, middleware.SessionCookieName)
		}
	}
}

// TestLogout_CookieSecureFollowsConfig exercises the real handler path (no DB:
// with no cookie and no Authorization header, Logout never calls the service)
// and asserts the cleared session cookie carries the config-driven Secure flag.
func TestLogout_CookieSecureFollowsConfig(t *testing.T) {
	for _, secure := range []bool{true, false} {
		h := &AuthHandler{SecureCookies: secure} // Svc nil: not dereferenced on the no-token path.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/logout", nil)

		h.Logout(rec, req)

		if rec.Code != http.StatusNoContent {
			t.Fatalf("Secure=%v: status=%d, want %d", secure, rec.Code, http.StatusNoContent)
		}
		var got *http.Cookie
		for _, c := range rec.Result().Cookies() {
			if c.Name == middleware.SessionCookieName {
				got = c
			}
		}
		if got == nil {
			t.Fatalf("Secure=%v: no %q cookie set", secure, middleware.SessionCookieName)
			continue
		}
		if got.Secure != secure {
			t.Fatalf("Secure=%v: cleared cookie.Secure=%v, want %v", secure, got.Secure, secure)
		}
		if !got.HttpOnly {
			t.Fatalf("Secure=%v: cleared cookie must stay HttpOnly", secure)
		}
	}
}
