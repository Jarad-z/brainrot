//go:build integration

package handler_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/handler"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func insertTestArtifact(t *testing.T, ctx context.Context, q *dbgen.Queries, projID, cardID uuid.UUID) dbgen.Artifact {
	t.Helper()
	cid := cardID
	art, err := q.InsertArtifact(ctx, dbgen.InsertArtifactParams{
		ProjectID:  projID,
		TaskCardID: &cid,
		TaskRunID:  nil,
		Filename:   "x.txt",
		MimeType:   "text/plain",
		SizeBytes:  1,
		BlobKey:    "k-" + uuid.NewString(),
		Sha256:     "abcd",
		Source:     "auto",
	})
	require.NoError(t, err)
	return art
}

func buildArtifactRouter(t *testing.T, authS *service.Auth, artS *service.Artifact) *chi.Mux {
	t.Helper()
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authS}
	artH := &handler.ArtifactHandler{Svc: artS}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Patch("/api/v1/artifacts/{artifact_id}", artH.PatchExcluded)
	})
	return r
}

func TestArtifact_PatchExcluded_EditorReturns204(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	artS := service.NewArtifact(pool, q, bs)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "art-h-edit-o@x", "O", "pwpw1234")
	require.NoError(t, err)
	editor, err := authS.Register(ctx, "art-h-edit-e@x", "E", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "art-h-edit")
	require.NoError(t, err)
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))
	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner.ID, p.ID, "Card", "", 1.0)
	require.NoError(t, err)
	art := insertTestArtifact(t, ctx, q, p.ID, card.ID)

	srv := httptest.NewServer(buildArtifactRouter(t, authS, artS))
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "art-h-edit-e@x", "pwpw1234")

	req, _ := http.NewRequest("PATCH",
		srv.URL+"/api/v1/artifacts/"+art.ID.String(),
		strings.NewReader(`{"excluded":true}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNoContent, resp.StatusCode)

	got, err := q.GetArtifact(ctx, art.ID)
	require.NoError(t, err)
	require.True(t, got.Excluded)
}

func TestArtifact_PatchExcluded_ViewerReturns403(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	artS := service.NewArtifact(pool, q, bs)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "art-h-view-o@x", "O", "pwpw1234")
	require.NoError(t, err)
	viewer, err := authS.Register(ctx, "art-h-view-v@x", "V", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "art-h-view")
	require.NoError(t, err)
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner.ID, p.ID, "Card", "", 1.0)
	require.NoError(t, err)
	art := insertTestArtifact(t, ctx, q, p.ID, card.ID)

	srv := httptest.NewServer(buildArtifactRouter(t, authS, artS))
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "art-h-view-v@x", "pwpw1234")

	req, _ := http.NewRequest("PATCH",
		srv.URL+"/api/v1/artifacts/"+art.ID.String(),
		strings.NewReader(`{"excluded":true}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestArtifact_PatchExcluded_BadJSON400(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	artS := service.NewArtifact(pool, q, bs)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "art-h-bad-o@x", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "art-h-bad")
	require.NoError(t, err)
	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner.ID, p.ID, "Card", "", 1.0)
	require.NoError(t, err)
	art := insertTestArtifact(t, ctx, q, p.ID, card.ID)

	srv := httptest.NewServer(buildArtifactRouter(t, authS, artS))
	t.Cleanup(srv.Close)
	cookies := loginCookies(t, srv, "art-h-bad-o@x", "pwpw1234")

	req, _ := http.NewRequest("PATCH",
		srv.URL+"/api/v1/artifacts/"+art.ID.String(),
		strings.NewReader(`{`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}
