//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func makeArtifact(t *testing.T, ctx context.Context, q *dbgen.Queries, projID, cardID uuid.UUID) dbgen.Artifact {
	t.Helper()
	cid := cardID
	art, err := q.InsertArtifact(ctx, dbgen.InsertArtifactParams{
		ProjectID:  projID,
		TaskCardID: &cid,
		TaskRunID:  nil,
		Filename:   "test.txt",
		MimeType:   "text/plain",
		SizeBytes:  4,
		BlobKey:    "test-key-" + uuid.NewString(),
		Sha256:     "deadbeef",
		Source:     "auto",
	})
	require.NoError(t, err)
	return art
}

func TestArtifact_SetExcluded_EditorAllowed(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	taskS := service.NewTask(pool, q, wsS, pjS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	artS := service.NewArtifact(pool, q, bs)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "owner-excl-edit@a", "Owner", "pwpw1234")
	require.NoError(t, err)
	editor, err := authS.Register(ctx, "editor-excl-edit@a", "Editor", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "art-excl-edit")
	require.NoError(t, err)
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))
	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := taskS.Create(ctx, owner.ID, p.ID, "Card", "", 1.0)
	require.NoError(t, err)

	art := makeArtifact(t, ctx, q, p.ID, card.ID)

	require.NoError(t, artS.SetExcluded(ctx, editor.ID, art.ID, true))
	got, err := artS.Get(ctx, editor.ID, art.ID)
	require.NoError(t, err)
	require.True(t, got.Excluded)
}

func TestArtifact_SetExcluded_ViewerForbidden(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	taskS := service.NewTask(pool, q, wsS, pjS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	artS := service.NewArtifact(pool, q, bs)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "owner-excl-view@a", "Owner", "pwpw1234")
	require.NoError(t, err)
	viewer, err := authS.Register(ctx, "viewer-excl-view@a", "Viewer", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "art-excl-view")
	require.NoError(t, err)
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := taskS.Create(ctx, owner.ID, p.ID, "Card", "", 1.0)
	require.NoError(t, err)

	art := makeArtifact(t, ctx, q, p.ID, card.ID)

	err = artS.SetExcluded(ctx, viewer.ID, art.ID, true)
	require.ErrorIs(t, err, service.ErrForbidden)
}

func TestArtifact_SetExcluded_UnknownArtifact404(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	artS := service.NewArtifact(pool, q, bs)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "owner-excl-404@a", "Owner", "pwpw1234")
	require.NoError(t, err)
	_, err = wsS.Create(ctx, owner.ID, "W", "art-excl-404")
	require.NoError(t, err)
	_ = pjS

	err = artS.SetExcluded(ctx, owner.ID, uuid.New(), true)
	require.Error(t, err)
	require.Contains(t, err.Error(), "not found")
}
