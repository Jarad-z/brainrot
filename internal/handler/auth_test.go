//go:build integration

package handler_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func newTestServer(t *testing.T) (*httptest.Server, *service.Auth) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	r := buildRouterForTest(auth, ws)
	s := httptest.NewServer(r)
	t.Cleanup(s.Close)
	return s, auth
}

func TestAuth_E2E_LoginReturnsCookie_ProtectsMe(t *testing.T) {
	s, _ := newTestServer(t)
	c := http.Client{}

	body, _ := json.Marshal(map[string]string{"email": "x@x", "name": "X", "password": "abcdefgh"})
	resp, err := c.Post(s.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	resp.Body.Close()

	resp, err = c.Get(s.URL + "/api/v1/me")
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	resp.Body.Close()

	body, _ = json.Marshal(map[string]string{"email": "x@x", "password": "abcdefgh"})
	resp, err = c.Post(s.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, resp.StatusCode)
	cookies := resp.Cookies()
	require.NotEmpty(t, cookies)
	resp.Body.Close()

	req, _ := http.NewRequest("GET", s.URL+"/api/v1/me", nil)
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	resp, err = c.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.Contains(t, string(b), "x@x")
}

func TestWorkspace_E2E_CreateRequiresAuth(t *testing.T) {
	s, _ := newTestServer(t)
	c := http.Client{}

	body, _ := json.Marshal(map[string]string{"name": "Acme", "slug": "acme"})
	resp, err := c.Post(s.URL+"/api/v1/workspaces", "application/json", bytes.NewReader(body))
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	resp.Body.Close()
}

func TestWorkspace_E2E_OwnerCanCreate(t *testing.T) {
	s, _ := newTestServer(t)
	c := http.Client{}

	regBody, _ := json.Marshal(map[string]string{"email": "owner@x", "name": "O", "password": "abcdefgh"})
	resp, err := c.Post(s.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(regBody))
	require.NoError(t, err)
	resp.Body.Close()

	loginBody, _ := json.Marshal(map[string]string{"email": "owner@x", "password": "abcdefgh"})
	resp, err = c.Post(s.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
	require.NoError(t, err)
	cookies := resp.Cookies()
	resp.Body.Close()

	wsBody, _ := json.Marshal(map[string]string{"name": "Acme", "slug": "acme"})
	req, _ := http.NewRequest("POST", s.URL+"/api/v1/workspaces", bytes.NewReader(wsBody))
	req.Header.Set("Content-Type", "application/json")
	for _, ck := range cookies {
		req.AddCookie(ck)
	}
	resp, err = c.Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	resp.Body.Close()
}
