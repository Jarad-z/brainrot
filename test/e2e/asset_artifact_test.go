//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
)

func TestE2E_AssetAndArtifact(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "asset@e2e.test", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-asset")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)
	h.StartDaemon(ctx, "d", scriptReplyOnce("ok"), tok)
	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 5*time.Second, 100*time.Millisecond)
	rts, _ := h.Runtime.ListByWorkspace(ctx, w.ID)

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rts[0].ID, Handle: "as", Name: "AS",
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// --- Flow 1: asset upload + content roundtrip via the blob store ---
	const assetContent = "hello world"
	a, err := h.Asset.Upload(ctx, owner.ID, p.ID, "hello.txt", "text/plain",
		bytes.NewReader([]byte(assetContent)))
	require.NoError(t, err)
	require.NotEmpty(t, a.BlobKey)
	require.Equal(t, "hello.txt", a.Filename)
	require.Equal(t, int64(len(assetContent)), a.SizeBytes)

	lst, err := h.Asset.ListByProject(ctx, owner.ID, p.ID)
	require.NoError(t, err)
	require.Len(t, lst, 1)
	require.Equal(t, a.ID, lst[0].ID)

	rdr, err := h.BlobStore.Get(ctx, a.BlobKey)
	require.NoError(t, err)
	gotBytes, err := io.ReadAll(rdr)
	require.NoError(t, err)
	require.NoError(t, rdr.Close())
	require.Equal(t, assetContent, string(gotBytes))

	// --- Flow 2: run produces an artifact via the daemon-side service path ---
	_, runs, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@as go",
		[]string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	runID := runs[0].RunID

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && all[0].Status == "done"
	}, 10*time.Second, 100*time.Millisecond)

	const artifactContent = "daemon log line\n"
	artID, err := h.Artifact.UploadFromDaemon(ctx, rts[0].ID, runID, "log.txt", "text/plain",
		bytes.NewReader([]byte(artifactContent)))
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, artID, "artifact ID must be non-nil")
}
