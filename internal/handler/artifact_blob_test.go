//go:build integration

package handler_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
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

// insertArtifactWithBlob stores real bytes in the blob store and inserts a
// matching artifact row, so the gap-31 /blob download endpoint can stream them
// back. Unlike insertTestArtifact (fake blob key, no file), this round-trips
// through bs.Put so GetWithBlob → ServeContent has actual content to serve.
func insertArtifactWithBlob(
	t *testing.T, ctx context.Context, q *dbgen.Queries, bs blob.BlobStore,
	projID, cardID uuid.UUID, filename, mime string, body []byte,
) dbgen.Artifact {
	t.Helper()
	key, err := bs.Put(ctx, filename, mime, bytes.NewReader(body))
	require.NoError(t, err)
	cid := cardID
	art, err := q.InsertArtifact(ctx, dbgen.InsertArtifactParams{
		ProjectID:  projID,
		TaskCardID: &cid,
		TaskRunID:  nil,
		Filename:   filename,
		MimeType:   mime,
		SizeBytes:  int64(len(body)),
		BlobKey:    key,
		Sha256:     "deadbeef",
		Source:     "auto",
	})
	require.NoError(t, err)
	return art
}

func buildArtifactBlobRouter(t *testing.T, authS *service.Auth, artS *service.Artifact) *chi.Mux {
	t.Helper()
	r := chi.NewRouter()
	ah := &handler.AuthHandler{Svc: authS}
	artH := &handler.ArtifactHandler{Svc: artS}
	r.Post("/api/v1/auth/login", ah.Login)
	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireSession(authS))
		r.Get("/api/v1/artifacts/{artifact_id}/blob", artH.Download)
	})
	return r
}

// artifactBlobFixture spins up the full service stack + an owner-owned card with
// a PNG-ish artifact, returning everything the cases below need.
type artifactBlobFixture struct {
	srv      *httptest.Server
	q        *dbgen.Queries
	authS    *service.Auth
	art      dbgen.Artifact
	body     []byte
	ownerEml string
	ownerPw  string
}

func newArtifactBlobFixture(t *testing.T, slug string, body []byte, mime string) artifactBlobFixture {
	t.Helper()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	artS := service.NewArtifact(pool, q, bs)
	ctx := context.Background()

	ownerEml := "art-blob-" + slug + "-o@x"
	owner, err := authS.Register(ctx, ownerEml, "O", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "art-blob-"+slug)
	require.NoError(t, err)
	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner.ID, p.ID, "Card", "", 1.0)
	require.NoError(t, err)
	art := insertArtifactWithBlob(t, ctx, q, bs, p.ID, card.ID, "out.png", mime, body)

	srv := httptest.NewServer(buildArtifactBlobRouter(t, authS, artS))
	t.Cleanup(srv.Close)
	return artifactBlobFixture{srv: srv, q: q, authS: authS, art: art, body: body, ownerEml: ownerEml, ownerPw: "pwpw1234"}
}

// Case J — a workspace member gets 200 + the exact bytes + the row's mime type.
func TestArtifactBlob_Member_Returns200AndBytes(t *testing.T) {
	body := []byte("\x89PNG\r\n\x1a\n-fake-png-bytes")
	fx := newArtifactBlobFixture(t, "ok", body, "image/png")
	cookies := loginCookies(t, fx.srv, fx.ownerEml, fx.ownerPw)

	req, _ := http.NewRequest("GET", fx.srv.URL+"/api/v1/artifacts/"+fx.art.ID.String()+"/blob", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "image/png", resp.Header.Get("Content-Type"))
	require.Equal(t, "bytes", resp.Header.Get("Accept-Ranges"))
	got, _ := io.ReadAll(resp.Body)
	require.Equal(t, body, got)
}

// Case K — a logged-in non-member gets 403 (the row exists, they're not in the ws).
func TestArtifactBlob_NonMember_Returns403(t *testing.T) {
	fx := newArtifactBlobFixture(t, "403", []byte("secret"), "image/png")
	ctx := context.Background()
	// An outsider: a registered user who is NOT a member of the artifact's
	// workspace. Registering through the fixture's Auth (same pool) is enough —
	// they just never get AddMember'd.
	outEml := "art-blob-403-out@x"
	_, err := fx.authS.Register(ctx, outEml, "Out", "pwpw1234")
	require.NoError(t, err)
	cookies := loginCookies(t, fx.srv, outEml, "pwpw1234")

	req, _ := http.NewRequest("GET", fx.srv.URL+"/api/v1/artifacts/"+fx.art.ID.String()+"/blob", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

// Case L — unknown artifact id gets 404, not 403 (no existence oracle).
func TestArtifactBlob_UnknownID_Returns404(t *testing.T) {
	fx := newArtifactBlobFixture(t, "404", []byte("x"), "image/png")
	cookies := loginCookies(t, fx.srv, fx.ownerEml, fx.ownerPw)

	req, _ := http.NewRequest("GET", fx.srv.URL+"/api/v1/artifacts/"+uuid.NewString()+"/blob", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}

// Case M — a Range request gets 206 + the requested slice (ServeContent path).
func TestArtifactBlob_Range_Returns206(t *testing.T) {
	body := []byte("0123456789abcdef")
	fx := newArtifactBlobFixture(t, "range", body, "image/png")
	cookies := loginCookies(t, fx.srv, fx.ownerEml, fx.ownerPw)

	req, _ := http.NewRequest("GET", fx.srv.URL+"/api/v1/artifacts/"+fx.art.ID.String()+"/blob", nil)
	req.Header.Set("Range", "bytes=0-3")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	require.Equal(t, http.StatusPartialContent, resp.StatusCode)
	got, _ := io.ReadAll(resp.Body)
	require.Equal(t, []byte("0123"), got)
}

// Case F — a malformed uuid gets 400 before any service call.
func TestArtifactBlob_BadUUID_Returns400(t *testing.T) {
	fx := newArtifactBlobFixture(t, "400", []byte("x"), "image/png")
	cookies := loginCookies(t, fx.srv, fx.ownerEml, fx.ownerPw)

	req, _ := http.NewRequest("GET", fx.srv.URL+"/api/v1/artifacts/not-a-uuid/blob", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
}
