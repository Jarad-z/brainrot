package handler

import (
	"net/http"
	"testing"
)

func TestOriginAllowed(t *testing.T) {
	allowed := []string{"http://localhost:3000", "https://brainrot.example.com"}
	cases := []struct {
		name   string
		origin string
		want   bool
	}{
		{"allowlisted dev origin", "http://localhost:3000", true},
		{"allowlisted prod origin", "https://brainrot.example.com", true},
		{"case-insensitive host", "https://BRAINROT.EXAMPLE.COM", true},
		{"foreign origin rejected", "https://evil.example.com", false},
		{"missing origin rejected", "", false},
		{"scheme mismatch rejected", "https://localhost:3000", false},
		{"port mismatch rejected", "http://localhost:3001", false},
		{"path-suffixed origin rejected", "http://localhost:3000/x", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := originAllowed(tc.origin, allowed); got != tc.want {
				t.Fatalf("originAllowed(%q) = %v, want %v", tc.origin, got, tc.want)
			}
		})
	}
}

// TestBrowserWSHandler_CheckOrigin exercises the upgrader's CheckOrigin closure
// the way gorilla does — through an *http.Request carrying an Origin header.
func TestBrowserWSHandler_CheckOrigin(t *testing.T) {
	h := &BrowserWSHandler{AllowedOrigins: []string{"http://localhost:3000"}}
	check := h.upgrader().CheckOrigin

	req := func(origin string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, "http://server/ws/", nil)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		return r
	}

	if !check(req("http://localhost:3000")) {
		t.Fatal("expected allowlisted Origin to pass CheckOrigin")
	}
	if check(req("https://evil.example.com")) {
		t.Fatal("expected foreign Origin to fail CheckOrigin")
	}
	if check(req("")) {
		t.Fatal("expected missing Origin to fail CheckOrigin")
	}
}

func TestBrowserWSOrigins_EnvOverride(t *testing.T) {
	t.Setenv("BRAINROT_ALLOWED_WS_ORIGINS", " https://a.example.com , https://b.example.com ,")
	got := BrowserWSOrigins()
	want := []string{"https://a.example.com", "https://b.example.com"}
	if len(got) != len(want) {
		t.Fatalf("BrowserWSOrigins() = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("BrowserWSOrigins()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBrowserWSOrigins_DefaultWhenUnset(t *testing.T) {
	t.Setenv("BRAINROT_ALLOWED_WS_ORIGINS", "")
	got := BrowserWSOrigins()
	if len(got) == 0 {
		t.Fatal("expected non-empty default browser WS origins when env unset")
	}
	// Dev default must include the Next.js dev server origin.
	found := false
	for _, o := range got {
		if o == "http://localhost:3000" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("default origins %v missing http://localhost:3000", got)
	}
}
