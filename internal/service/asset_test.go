//go:build integration

package service_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestAsset_UploadStoresBlobAndRow(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	bs, _ := blob.NewLocalFS(t.TempDir())
	asS := service.NewAsset(pool, q, wsS, pjS, bs)
	ctx := context.Background()

	u, _ := authS.Register(ctx, "u@a", "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wa")
	p, _ := pjS.Create(ctx, u.ID, w.ID, "P", "")

	row, err := asS.Upload(ctx, u.ID, p.ID, "brief.pdf", "application/pdf", bytes.NewReader([]byte("PDFDATA")))
	require.NoError(t, err)
	require.Equal(t, int64(7), row.SizeBytes)
	require.Equal(t, "brief.pdf", row.Filename)

	rc, err := bs.Get(ctx, row.BlobKey)
	require.NoError(t, err)
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	require.Equal(t, "PDFDATA", string(got))
}
