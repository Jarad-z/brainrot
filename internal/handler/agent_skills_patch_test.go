//go:build integration

package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// A2 — PATCH semantics for `Skills *[]skillReq`:
//   - field absent          → preserve existing skills
//   - field present, empty  → clear skills
//   - field present, list   → replace skills
//
// `*[]T` is a common footgun: it's easy to write a patch handler that
// treats "field absent" and "field == empty" the same. This test pins
// each of the three cases on the wire.
func TestAgent_PatchSkills_NilEmptyPopulated(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@ps", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "wps")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	rt, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, err := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "w1", Name: "Writer",
		Skills: []service.SkillInput{
			{Name: "ship", Content: "# ship"},
			{Name: "review", Content: "# review"},
		},
	})
	require.NoError(t, err)

	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authSvc}
	agh := &handler.AgentHandler{Svc: agSvc}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authSvc))
		r.Patch("/api/v1/agents/{agent_id}", agh.Patch)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "o@ps", "pwpw1234")

	patch := func(body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequest("PATCH", srv.URL+"/api/v1/agents/"+ag.ID.String(), bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "patch body=%s", body)
		var out map[string]any
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
		return out
	}

	// Case 1: PATCH without skills → preserve.
	got := patch(`{"name":"Renamed"}`)
	require.Equal(t, "Renamed", got["name"])
	skills, _ := got["skills"].([]any)
	require.Len(t, skills, 2, "absent skills field must preserve existing two")

	// Case 2: PATCH skills=[] → clear.
	got = patch(`{"skills":[]}`)
	skills, _ = got["skills"].([]any)
	require.Empty(t, skills, "explicit empty skills must clear")

	// Case 3: PATCH skills=[{...}] → replace.
	got = patch(`{"skills":[{"name":"deploy","description":"d","content":"# deploy"}]}`)
	skills, _ = got["skills"].([]any)
	require.Len(t, skills, 1)
	first := skills[0].(map[string]any)
	require.Equal(t, "deploy", first["name"])
	require.Equal(t, "# deploy", first["content"])

	// Case 4: confirm Case 3 persisted — fetch fresh and reverify.
	cur, err := agSvc.Get(ctx, ag.ID)
	require.NoError(t, err)
	var persisted []map[string]any
	require.NoError(t, json.Unmarshal(cur.Skills, &persisted))
	require.Len(t, persisted, 1)
	require.Equal(t, "deploy", persisted[0]["name"])
}
