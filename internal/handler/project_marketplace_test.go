//go:build integration

package handler_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// buildProjectMarketplaceRouter wires the 7 project-template routes Task 14 will
// move into router.go — replicated here so the handler can be exercised in
// isolation, mirroring buildMarketplaceRouter in marketplace_test.go.
func buildProjectMarketplaceRouter(authS *service.Auth, pmh *handler.ProjectMarketplaceHandler) *chi.Mux {
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authS}
	r.Post("/api/v1/auth/register", ah.Register)
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Post("/api/v1/projects/{project_id}/publish", pmh.Publish)
		r.Post("/api/v1/templates/{template_id}/versions", pmh.PushVersion)
		r.Patch("/api/v1/templates/{template_id}/visibility", pmh.SetVisibility)
		r.Get("/api/v1/workspaces/{ws_id}/templates", pmh.ListByWorkspace)
		r.Get("/api/v1/marketplace/projects", pmh.Search)
		r.Get("/api/v1/marketplace/projects/{template_id}", pmh.Get)
		r.Post("/api/v1/workspaces/{ws_id}/project-forks", pmh.Fork)
	})
	return r
}

// TestProjectMarketplaceHandler_SearchEmpty is the leanest happy path: no public
// templates exist, so GET /marketplace/projects returns 200 + [] (not null).
func TestProjectMarketplaceHandler_SearchEmpty(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	pmS := service.NewProjectMarketplace(pool, q, bus, wsS, agS, pjS)
	ctx := context.Background()

	_, err := authS.Register(ctx, "searcher@pm", "Searcher", "pwpw1234")
	require.NoError(t, err)

	pmh := &handler.ProjectMarketplaceHandler{Svc: pmS}
	srv := httptest.NewServer(buildProjectMarketplaceRouter(authS, pmh))
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "searcher@pm", "pwpw1234")

	req := authedReq(t, "GET", srv.URL+"/api/v1/marketplace/projects", "", cookies)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var views []map[string]any
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&views))
	require.Len(t, views, 0)
}

// TestProjectMarketplaceHandler_FullLifecycle drives the whole REST surface end
// to end through HTTP:
//
//	publish -> push version -> list (private) -> set visibility public ->
//	search -> get detail -> fork into a second workspace.
//
// Asserts the success status codes (201 creates, 204 visibility, 200 reads) and
// that the forked project lands in the target workspace.
func TestProjectMarketplaceHandler_FullLifecycle(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	msgS := service.NewMessage(pool, q, wsS, agS).WithBus(bus)
	pmS := service.NewProjectMarketplace(pool, q, bus, wsS, agS, pjS)
	ctx := context.Background()

	// Owner: builds a project with one agent + one mentioning message, then
	// publishes it as a template.
	owner, err := authS.Register(ctx, "owner@pmlc", "Owner", "pwpw1234")
	require.NoError(t, err)
	wsSrc, err := wsS.Create(ctx, owner.ID, "Source WS", "src-pmlc")
	require.NoError(t, err)
	tok, _, _ := rtS.IssueInstallToken(ctx, wsSrc.ID, owner.ID, time.Minute)
	rt, _, _ := rtS.Register(ctx, tok, "owner-host", "linux", "amd64", "M")
	writer, err := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: wsSrc.ID, RuntimeID: rt.ID,
		Handle: "writer", Name: "Writer", Instructions: "you write",
	})
	require.NoError(t, err)
	proj, err := pjS.Create(ctx, owner.ID, wsSrc.ID, "Lifecycle Project", "the source project")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner.ID, proj.ID, "Task", "", 0)
	require.NoError(t, err)
	_, _, err = msgS.AppendUser(ctx, owner.ID, card.ID, "go @writer", []string{writer.ID.String()})
	require.NoError(t, err)

	// A second workspace owned by the same user, the fork target.
	wsDst, err := wsS.Create(ctx, owner.ID, "Dest WS", "dst-pmlc")
	require.NoError(t, err)

	pmh := &handler.ProjectMarketplaceHandler{Svc: pmS}
	srv := httptest.NewServer(buildProjectMarketplaceRouter(authS, pmh))
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "owner@pmlc", "pwpw1234")

	// 1. POST /projects/{id}/publish — 201 + template row.
	pubReq := authedReq(t, "POST",
		srv.URL+"/api/v1/projects/"+proj.ID.String()+"/publish",
		`{"name":"Lifecycle Template","description":"a template"}`, cookies)
	pubResp, err := http.DefaultClient.Do(pubReq)
	require.NoError(t, err)
	defer pubResp.Body.Close()
	require.Equal(t, http.StatusCreated, pubResp.StatusCode, "publish: %s", readAll(t, pubResp.Body))
	var tpl struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.NewDecoder(pubResp.Body).Decode(&tpl))
	require.NotEmpty(t, tpl.ID)

	// 2. POST /templates/{id}/versions — 201 + version row.
	verReq := authedReq(t, "POST",
		srv.URL+"/api/v1/templates/"+tpl.ID+"/versions",
		`{"version":"1.0.0"}`, cookies)
	verResp, err := http.DefaultClient.Do(verReq)
	require.NoError(t, err)
	defer verResp.Body.Close()
	require.Equal(t, http.StatusCreated, verResp.StatusCode, "push version: %s", readAll(t, verResp.Body))

	// 3. GET /workspaces/{ws_id}/templates — lists the (still private) template.
	listReq := authedReq(t, "GET",
		srv.URL+"/api/v1/workspaces/"+wsSrc.ID.String()+"/templates", "", cookies)
	listResp, err := http.DefaultClient.Do(listReq)
	require.NoError(t, err)
	defer listResp.Body.Close()
	require.Equal(t, http.StatusOK, listResp.StatusCode)
	var listed []map[string]any
	require.NoError(t, json.NewDecoder(listResp.Body).Decode(&listed))
	require.Len(t, listed, 1)

	// 4. PATCH /templates/{id}/visibility {public:true} — 204.
	visReq := authedReq(t, "PATCH",
		srv.URL+"/api/v1/templates/"+tpl.ID+"/visibility",
		`{"public":true}`, cookies)
	visResp, err := http.DefaultClient.Do(visReq)
	require.NoError(t, err)
	defer visResp.Body.Close()
	require.Equal(t, http.StatusNoContent, visResp.StatusCode)

	// 5. GET /marketplace/projects?q=Lifecycle — public search finds it.
	srchReq := authedReq(t, "GET",
		srv.URL+"/api/v1/marketplace/projects?q=Lifecycle", "", cookies)
	srchResp, err := http.DefaultClient.Do(srchReq)
	require.NoError(t, err)
	defer srchResp.Body.Close()
	require.Equal(t, http.StatusOK, srchResp.StatusCode)
	var hits []map[string]any
	require.NoError(t, json.NewDecoder(srchResp.Body).Decode(&hits))
	require.Len(t, hits, 1)
	require.Equal(t, tpl.ID, hits[0]["id"])

	// 6. GET /marketplace/projects/{id} — detail view, 200.
	detReq := authedReq(t, "GET",
		srv.URL+"/api/v1/marketplace/projects/"+tpl.ID, "", cookies)
	detResp, err := http.DefaultClient.Do(detReq)
	require.NoError(t, err)
	defer detResp.Body.Close()
	require.Equal(t, http.StatusOK, detResp.StatusCode)
	// IP boundary: the agent's instructions must never appear in the view.
	require.NotContains(t, readAll(t, detResp.Body), "you write")

	// 7. POST /workspaces/{ws_id}/project-forks — 201 + new project in wsDst.
	forkReq := authedReq(t, "POST",
		srv.URL+"/api/v1/workspaces/"+wsDst.ID.String()+"/project-forks",
		`{"template_id":"`+tpl.ID+`"}`, cookies)
	forkResp, err := http.DefaultClient.Do(forkReq)
	require.NoError(t, err)
	defer forkResp.Body.Close()
	require.Equal(t, http.StatusCreated, forkResp.StatusCode, "fork: %s", readAll(t, forkResp.Body))
	var forked struct {
		ID          string `json:"id"`
		WorkspaceID string `json:"workspace_id"`
		Name        string `json:"name"`
	}
	require.NoError(t, json.NewDecoder(forkResp.Body).Decode(&forked))
	require.NotEmpty(t, forked.ID)
	require.Equal(t, wsDst.ID.String(), forked.WorkspaceID)
	require.Equal(t, "Lifecycle Project", forked.Name)
}

// TestProjectMarketplaceHandler_GetMissing404 covers the not-public/not-found
// mapping: GET on a random (nonexistent) template id → 404.
func TestProjectMarketplaceHandler_GetMissing404(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	pmS := service.NewProjectMarketplace(pool, q, bus, wsS, agS, pjS)
	ctx := context.Background()

	_, err := authS.Register(ctx, "miss@pm", "Miss", "pwpw1234")
	require.NoError(t, err)

	pmh := &handler.ProjectMarketplaceHandler{Svc: pmS}
	srv := httptest.NewServer(buildProjectMarketplaceRouter(authS, pmh))
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "miss@pm", "pwpw1234")

	missing := "00000000-0000-0000-0000-000000000099"
	req := authedReq(t, "GET", srv.URL+"/api/v1/marketplace/projects/"+missing, "", cookies)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}
