//go:build integration

package service_test

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// authzFixture builds a workspace-A run owned by runtime A, plus two "foreign"
// runtimes that must NOT be able to write to A's run:
//   - rtViewer: a runtime registered in workspace A by a read-only VIEWER member
//     (IssueInstallToken explicitly allows owner/editor/viewer). It is a valid,
//     same-workspace runtime but did not have the run enqueued against it.
//   - rtCrossWS: a runtime in a different workspace B that learned the run_id.
//
// SEC-1: the four daemon write paths must reject both with ErrRunNotForRuntime
// (handler → 404) and perform zero mutation.
type authzFixture struct {
	pool    *pgxpool.Pool
	q       *dbgen.Queries
	run     *service.Run
	art     *service.Artifact
	appr    *service.Approval
	owner   service.User
	card    dbgen.TaskCard
	agent   dbgen.Agent
	runID   uuid.UUID

	rtOwner   uuid.UUID // owns the run
	rtViewer  uuid.UUID // same workspace, viewer-registered, does NOT own the run
	rtCrossWS uuid.UUID // different workspace
}

func newAuthzFixture(t *testing.T) *authzFixture {
	t.Helper()
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	runS := service.NewRun(pool, q)
	bs, _ := blob.NewLocalFS(t.TempDir())
	artS := service.NewArtifact(pool, q, bs)
	apprS := service.NewApproval(pool, q)

	// --- Workspace A: owner + an active runtime + a worker agent bound to it. ---
	owner, err := auth.Register(ctx, "authz-owner@m", "Owner", "pwpw1234")
	require.NoError(t, err)
	wsA, err := wsS.Create(ctx, owner.ID, "AuthzA", "authz-a")
	require.NoError(t, err)

	tokA, _, err := rtS.IssueInstallToken(ctx, wsA.ID, owner.ID, time.Minute)
	require.NoError(t, err)
	rtOwnerRow, _, err := rtS.Register(ctx, tokA, "host-a", "linux", "amd64", "RuntimeA")
	require.NoError(t, err)

	ag, err := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: wsA.ID, RuntimeID: rtOwnerRow.ID, Handle: "worker", Name: "Worker",
	})
	require.NoError(t, err)

	proj, err := pjS.Create(ctx, owner.ID, wsA.ID, "Proj", "")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner.ID, proj.ID, "Card", "", 0)
	require.NoError(t, err)

	// A user message @worker enqueues a run against rtOwner.
	_, runs, err := msgS.AppendUser(ctx, owner.ID, card.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	// --- A viewer member of workspace A who registers their own runtime. ---
	viewer, err := auth.Register(ctx, "authz-viewer@m", "Viewer", "pwpw1234")
	require.NoError(t, err)
	require.NoError(t, wsS.AddMember(ctx, wsA.ID, owner.ID, viewer.ID, service.RoleViewer))
	tokV, _, err := rtS.IssueInstallToken(ctx, wsA.ID, viewer.ID, time.Minute)
	require.NoError(t, err)
	rtViewerRow, _, err := rtS.Register(ctx, tokV, "host-v", "linux", "amd64", "RuntimeViewer")
	require.NoError(t, err)

	// --- Workspace B with its own runtime (cross-tenant attacker). ---
	other, err := auth.Register(ctx, "authz-other@m", "Other", "pwpw1234")
	require.NoError(t, err)
	wsB, err := wsS.Create(ctx, other.ID, "AuthzB", "authz-b")
	require.NoError(t, err)
	tokB, _, err := rtS.IssueInstallToken(ctx, wsB.ID, other.ID, time.Minute)
	require.NoError(t, err)
	rtCrossRow, _, err := rtS.Register(ctx, tokB, "host-b", "linux", "amd64", "RuntimeB")
	require.NoError(t, err)

	return &authzFixture{
		pool: pool, q: q, run: runS, art: artS, appr: apprS,
		owner: owner, card: card, agent: ag, runID: runs[0].RunID,
		rtOwner: rtOwnerRow.ID, rtViewer: rtViewerRow.ID, rtCrossWS: rtCrossRow.ID,
	}
}

func (f *authzFixture) messageCount(t *testing.T) int {
	t.Helper()
	msgs, err := f.q.ListMessagesByCard(context.Background(), f.card.ID)
	require.NoError(t, err)
	return len(msgs)
}

func (f *authzFixture) runStatus(t *testing.T) string {
	t.Helper()
	run, err := f.q.GetRun(context.Background(), f.runID)
	require.NoError(t, err)
	return run.Status
}

func (f *authzFixture) artifactCount(t *testing.T) int {
	t.Helper()
	cardID := f.card.ID
	rows, err := f.q.ListArtifactsByCard(context.Background(), dbgen.ListArtifactsByCardParams{
		TaskCardID: &cardID, IncludeExcluded: true,
	})
	require.NoError(t, err)
	return len(rows)
}

func (f *authzFixture) approvalCount(t *testing.T) int {
	t.Helper()
	rows, err := f.q.ListApprovalsByCard(context.Background(), f.card.ID)
	require.NoError(t, err)
	return len(rows)
}

// TestDaemonWrite_ForeignRuntimeRejectedNoMutation drives all four daemon write
// service methods with a runtime that does not own the run (both a same-workspace
// viewer-registered runtime and a cross-workspace runtime) and asserts each is
// rejected with ErrRunNotForRuntime and leaves zero DB mutation.
func TestDaemonWrite_ForeignRuntimeRejectedNoMutation(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		rt   func(f *authzFixture) uuid.UUID
	}{
		{"viewer_same_workspace", func(f *authzFixture) uuid.UUID { return f.rtViewer }},
		{"cross_workspace", func(f *authzFixture) uuid.UUID { return f.rtCrossWS }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthzFixture(t)
			foreign := tc.rt(f)

			msgsBefore := f.messageCount(t)
			statusBefore := f.runStatus(t)
			artsBefore := f.artifactCount(t)
			apprsBefore := f.approvalCount(t)

			// (1) AppendAgentMessage — forge an agent message.
			_, err := f.run.AppendAgentMessage(ctx, foreign, f.runID, 1,
				map[string]any{"type": "assistant_text", "payload": `{"text":"forged"}`})
			require.ErrorIs(t, err, service.ErrRunNotForRuntime)

			// (2) Complete — mark the run done.
			err = f.run.Complete(ctx, foreign, f.runID, "done", "", "")
			require.ErrorIs(t, err, service.ErrRunNotForRuntime)

			// (3) UploadFromDaemon — attach an artifact.
			_, err = f.art.UploadFromDaemon(ctx, foreign, f.runID, "evil.txt", "text/plain",
				bytes.NewReader([]byte("evil")))
			require.ErrorIs(t, err, service.ErrRunNotForRuntime)

			// (4) Approval.Request — create an approval request.
			_, err = f.appr.Request(ctx, foreign, f.runID.String(), "Bash",
				map[string]any{"command": "rm -rf /"}, time.Hour)
			require.ErrorIs(t, err, service.ErrRunNotForRuntime)

			// Zero mutation across the board.
			require.Equal(t, msgsBefore, f.messageCount(t), "no message may be inserted")
			require.Equal(t, statusBefore, f.runStatus(t), "run status must be unchanged")
			require.Equal(t, artsBefore, f.artifactCount(t), "no artifact may be stored")
			require.Equal(t, apprsBefore, f.approvalCount(t), "no approval row may be created")
		})
	}
}

// TestDaemonWrite_OwningRuntimeSucceeds is the positive control: the runtime the
// run was enqueued against can use all four write paths.
func TestDaemonWrite_OwningRuntimeSucceeds(t *testing.T) {
	ctx := context.Background()
	f := newAuthzFixture(t)

	// (1) AppendAgentMessage succeeds and inserts a row.
	msgsBefore := f.messageCount(t)
	_, err := f.run.AppendAgentMessage(ctx, f.rtOwner, f.runID, 1,
		map[string]any{"type": "assistant_text", "payload": `{"text":"real"}`})
	require.NoError(t, err)
	require.Equal(t, msgsBefore+1, f.messageCount(t))

	// (2) Approval.Request succeeds (do this before Complete, while run is live).
	_, err = f.appr.Request(ctx, f.rtOwner, f.runID.String(), "Bash",
		map[string]any{"command": "ls"}, time.Hour)
	require.NoError(t, err)
	require.Equal(t, 1, f.approvalCount(t))

	// (3) UploadFromDaemon succeeds.
	_, err = f.art.UploadFromDaemon(ctx, f.rtOwner, f.runID, "real.txt", "text/plain",
		bytes.NewReader([]byte("real")))
	require.NoError(t, err)
	require.Equal(t, 1, f.artifactCount(t))

	// (4) Complete succeeds and drives the run to a terminal status.
	require.NoError(t, f.run.Complete(ctx, f.rtOwner, f.runID, "done", "", ""))
	require.Equal(t, "done", f.runStatus(t))
}
