package handler

import (
	"context"
	"net/http"
	"os"
	"strings"

	"github.com/gorilla/websocket"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/realtime"
)

// defaultBrowserWSOrigins is the dev/desktop allowlist used when
// BRAINROT_ALLOWED_WS_ORIGINS is not set. It covers the Next.js dev server
// (:3000), the dev-proxy that unifies origin for SameSite=Lax cookies (:3001),
// and the frontend2 desktop proxy (:3011). Production origins must be supplied
// via the env var.
var defaultBrowserWSOrigins = []string{
	"http://localhost:3000",
	"http://localhost:3001",
	"http://localhost:3011",
	"http://127.0.0.1:3000",
	"http://127.0.0.1:3001",
	"http://127.0.0.1:3011",
}

// BrowserWSOrigins resolves the allowed-Origin list for the browser WebSocket
// handshake. It reads the comma-separated BRAINROT_ALLOWED_WS_ORIGINS env var
// (e.g. "https://brainrot.example.com,http://localhost:3000"); when unset it
// falls back to the dev/desktop defaults. Sourcing the allowlist from the
// environment (not a hardcoded inline literal) lets a prod deployment lock the
// browser hub to its real origin.
func BrowserWSOrigins() []string {
	raw := os.Getenv("BRAINROT_ALLOWED_WS_ORIGINS")
	if strings.TrimSpace(raw) == "" {
		return defaultBrowserWSOrigins
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if o := strings.TrimSpace(part); o != "" {
			out = append(out, o)
		}
	}
	if len(out) == 0 {
		return defaultBrowserWSOrigins
	}
	return out
}

// originAllowed reports whether the request's Origin header is in the allowlist.
// A missing/empty Origin is rejected: a same-origin browser dial always sends
// Origin, and refusing the empty case is the conservative CSWSH-safe default.
// Comparison is case-insensitive on the scheme+host (Origin headers carry no
// path), matching browser-emitted Origin values.
func originAllowed(origin string, allowed []string) bool {
	if origin == "" {
		return false
	}
	for _, a := range allowed {
		if strings.EqualFold(origin, a) {
			return true
		}
	}
	return false
}

type BrowserWSHandler struct {
	Hub *realtime.Hub
	// AllowedOrigins is the Origin allowlist enforced on the WS handshake to
	// defend against Cross-Site WebSocket Hijacking (the /ws handshake is a
	// credentialed GET carrying the brainrot_session cookie). When empty, the
	// handler falls back to BrowserWSOrigins().
	AllowedOrigins []string
}

// upgrader builds the per-handler gorilla upgrader. The browser hub has its own
// upgrader (distinct from the daemon WS hub's permissive one) so its
// cookie-authenticated handshake is Origin-checked while the header-authenticated
// daemon handshake is not — the two trust models are no longer conflated.
func (h *BrowserWSHandler) upgrader() websocket.Upgrader {
	allowed := h.AllowedOrigins
	if len(allowed) == 0 {
		allowed = BrowserWSOrigins()
	}
	return websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			return originAllowed(r.Header.Get("Origin"), allowed)
		},
	}
}

func (h *BrowserWSHandler) Serve(w http.ResponseWriter, r *http.Request) {
	user, err := middleware.UserFromCtx(r.Context())
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	up := h.upgrader()
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		// Upgrade already wrote a 403 when CheckOrigin rejected the handshake.
		return
	}
	// Use a fresh context: r.Context() is canceled the instant Serve returns,
	// which would kill the WebSocket pumps. The pumps watch their own conn
	// for close instead.
	c := realtime.NewClient(user.ID, conn, h.Hub)
	// Auto-subscribe to the user's personal event scope (DM, friend, invitation).
	// Other scopes (workspace/project/task) remain client-driven.
	if err := h.Hub.Subscribe(c, realtime.Scope{Name: realtime.ScopeUser, ID: user.ID}); err != nil {
		_ = conn.Close()
		return
	}
	go c.Run(context.Background())
}
