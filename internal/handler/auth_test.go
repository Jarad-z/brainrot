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

func TestWorkspace_E2E_ListReturnsOnlyMyWorkspaces(t *testing.T) {
	s, _ := newTestServer(t)
	c := http.Client{}

	register := func(email string) []*http.Cookie {
		body, _ := json.Marshal(map[string]string{"email": email, "name": email, "password": "abcdefgh"})
		resp, err := c.Post(s.URL+"/api/v1/auth/register", "application/json", bytes.NewReader(body))
		require.NoError(t, err)
		resp.Body.Close()
		loginBody, _ := json.Marshal(map[string]string{"email": email, "password": "abcdefgh"})
		resp, err = c.Post(s.URL+"/api/v1/auth/login", "application/json", bytes.NewReader(loginBody))
		require.NoError(t, err)
		cks := resp.Cookies()
		resp.Body.Close()
		return cks
	}

	createWS := func(cks []*http.Cookie, name, slug string) {
		wsBody, _ := json.Marshal(map[string]string{"name": name, "slug": slug})
		req, _ := http.NewRequest("POST", s.URL+"/api/v1/workspaces", bytes.NewReader(wsBody))
		req.Header.Set("Content-Type", "application/json")
		for _, ck := range cks {
			req.AddCookie(ck)
		}
		resp, err := c.Do(req)
		require.NoError(t, err)
		require.Equal(t, http.StatusCreated, resp.StatusCode)
		resp.Body.Close()
	}

	listWS := func(cks []*http.Cookie) (int, []map[string]any) {
		req, _ := http.NewRequest("GET", s.URL+"/api/v1/workspaces", nil)
		for _, ck := range cks {
			req.AddCookie(ck)
		}
		resp, err := c.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, nil
		}
		var got []map[string]any
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&got))
		return resp.StatusCode, got
	}

	// Unauthed.
	resp, err := c.Get(s.URL + "/api/v1/workspaces")
	require.NoError(t, err)
	require.Equal(t, http.StatusUnauthorized, resp.StatusCode)
	resp.Body.Close()

	// Alice has two workspaces, Bob has one. Each should see only their own.
	aliceCks := register("alice@x")
	bobCks := register("bob@x")
	createWS(aliceCks, "Alice1", "alice-1")
	createWS(aliceCks, "Alice2", "alice-2")
	createWS(bobCks, "BobOnly", "bob-1")

	code, list := listWS(aliceCks)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, list, 2)
	slugs := []string{list[0]["slug"].(string), list[1]["slug"].(string)}
	require.ElementsMatch(t, []string{"alice-1", "alice-2"}, slugs)

	code, list = listWS(bobCks)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, list, 1)
	require.Equal(t, "bob-1", list[0]["slug"])

	// Brand new user with no workspaces sees [].
	carolCks := register("carol@x")
	code, list = listWS(carolCks)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, list, 0)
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
