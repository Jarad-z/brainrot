//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
)

type apiClient struct {
	t       *testing.T
	baseURL string
	hc      *http.Client
	token   string
}

func newAPI(t *testing.T, h *Harness) *apiClient {
	return &apiClient{t: t, baseURL: h.Server.URL, hc: h.HTTPClient}
}

func (c *apiClient) WithToken(tok string) *apiClient {
	cp := *c
	cp.token = tok
	return &cp
}

// doRaw returns the full response so callers can inspect cookies / headers.
func (c *apiClient) doRaw(method, path string, body any) (*http.Response, []byte) {
	c.t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(c.t, err)
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.baseURL+path, rdr)
	require.NoError(c.t, err)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.hc.Do(req)
	require.NoError(c.t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(c.t, err)
	return resp, b
}

func (c *apiClient) do(method, path string, body any) (int, []byte) {
	resp, b := c.doRaw(method, path, body)
	return resp.StatusCode, b
}

func (c *apiClient) Post(path string, body any) (int, []byte)  { return c.do("POST", path, body) }
func (c *apiClient) Get(path string) (int, []byte)             { return c.do("GET", path, nil) }
func (c *apiClient) Patch(path string, body any) (int, []byte) { return c.do("PATCH", path, body) }
func (c *apiClient) Delete(path string) (int, []byte)          { return c.do("DELETE", path, nil) }

// Login registers + logs in, returning the session token from the cookie.
// Register status of 201 or 409 (already exists) is acceptable, to keep
// Login idempotent across test reruns within the same harness.
func (c *apiClient) Login(email, name, password string) string {
	c.t.Helper()
	st, regBody := c.Post("/api/v1/auth/register", map[string]string{
		"email": email, "name": name, "password": password,
	})
	require.Truef(c.t, st == 201 || st == 409, "register status=%d body=%s", st, string(regBody))

	resp, body := c.doRaw("POST", "/api/v1/auth/login", map[string]string{
		"email": email, "password": password,
	})
	require.Equalf(c.t, 204, resp.StatusCode, "login status=%d body=%s", resp.StatusCode, string(body))

	for _, ck := range resp.Cookies() {
		if ck.Name == middleware.SessionCookieName {
			require.NotEmpty(c.t, ck.Value, "session cookie present but empty")
			return ck.Value
		}
	}
	c.t.Fatalf("login response did not set %s cookie", middleware.SessionCookieName)
	return ""
}

// pickSessionCookie extracts the brainrot_session cookie value from an HTTP
// response. Fails the test immediately if the cookie is absent.
func pickSessionCookie(t *testing.T, resp *http.Response) string {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == middleware.SessionCookieName {
			return c.Value
		}
	}
	t.Fatalf("no %s cookie in response", middleware.SessionCookieName)
	return ""
}
