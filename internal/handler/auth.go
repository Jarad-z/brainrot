package handler

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

type AuthHandler struct {
	Svc *service.Auth
	// SecureCookies controls the `Secure` attribute on the session cookie.
	// It MUST be true for any non-loopback deployment so the session token
	// never rides a plaintext/downgraded connection (the cookie value is a
	// directly replayable bearer credential). It is config-driven from
	// cmd/server (SESSION_COOKIE_SECURE, default true). See SEC-3 in
	// docs/CODE_REVIEW_SPEC.md and the deployment notes in docs/ARCHITECTURE.md.
	SecureCookies bool
}

// sessionCookie builds the session cookie with the security attributes that
// every path (login set, logout clear) must share: HttpOnly, SameSite=Lax,
// and a config-driven Secure flag. Keeping this in one helper guarantees the
// flags can't drift between set and clear.
func sessionCookie(value string, expires time.Time, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     middleware.SessionCookieName,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
}

type registerReq struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Name     string `json:"name"`
}

type loginReq struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (h *AuthHandler) Register(w http.ResponseWriter, r *http.Request) {
	var req registerReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	u, err := h.Svc.Register(r.Context(), req.Email, req.Name, req.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusCreated, u)
}

func (h *AuthHandler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	tok, exp, err := h.Svc.Login(r.Context(), req.Email, req.Password)
	if err != nil {
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
		return
	}
	http.SetCookie(w, sessionCookie(tok, exp, h.SecureCookies))
	// Body intentionally empty: token is delivered via HttpOnly cookie only,
	// never echoed in the response body. See docs/BACKEND_GAPS.md #7.
	w.WriteHeader(http.StatusNoContent)
}

func (h *AuthHandler) Logout(w http.ResponseWriter, r *http.Request) {
	tok := ""
	if c, err := r.Cookie(middleware.SessionCookieName); err == nil && c.Value != "" {
		tok = c.Value
	} else if hdr := r.Header.Get("Authorization"); len(hdr) > 7 && hdr[:7] == "Bearer " {
		tok = hdr[7:]
	}
	if tok != "" {
		_ = h.Svc.Logout(r.Context(), tok)
	}
	http.SetCookie(w, sessionCookie("", time.Unix(0, 0), h.SecureCookies))
	w.WriteHeader(http.StatusNoContent)
}

func (h *AuthHandler) Me(w http.ResponseWriter, r *http.Request) {
	u, _ := middleware.UserFromCtx(r.Context())
	writeJSON(w, http.StatusOK, u)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
