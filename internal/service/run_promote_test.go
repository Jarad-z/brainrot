//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// promoteFixture builds an owner + workspace + runtime + project + card and
// returns the service set most of these tests reuse.
type promoteFixture struct {
	q     *dbgen.Queries
	auth  *service.Auth
	ws    *service.Workspace
	rt    *service.Runtime
	ag    *service.Agent
	pj    *service.Project
	tk    *service.Task
	msg   *service.Message
	run   *service.Run
	owner service.User
	wsRow dbgen.Workspace
	rtRow dbgen.AgentRuntime
	proj  dbgen.Project
	card  dbgen.TaskCard
}

func newPromoteFixture(t *testing.T) *promoteFixture {
	t.Helper()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	rt := service.NewRuntime(pool, q)
	ag := service.NewAgent(pool, q, ws)
	pj := service.NewProject(pool, q, ws)
	tk := service.NewTask(pool, q, ws, pj)
	msg := service.NewMessage(pool, q, ws, ag)
	run := service.NewRun(pool, q)
	ctx := context.Background()

	owner, err := auth.Register(ctx, "promote-owner@m", "Owner", "pwpw1234")
	require.NoError(t, err)
	w, err := ws.Create(ctx, owner.ID, "PromoteWS", "promote-ws")
	require.NoError(t, err)
	tok, _, err := rt.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	require.NoError(t, err)
	rtRow, _, err := rt.Register(ctx, tok, "host", "linux", "amd64", "Machine")
	require.NoError(t, err)
	p, err := pj.Create(ctx, owner.ID, w.ID, "Proj", "")
	require.NoError(t, err)
	card, err := tk.Create(ctx, owner.ID, p.ID, "Card", "", 0)
	require.NoError(t, err)

	return &promoteFixture{
		q: q, auth: auth, ws: ws, rt: rt, ag: ag, pj: pj, tk: tk, msg: msg, run: run,
		owner: owner, wsRow: w, rtRow: rtRow, proj: p, card: card,
	}
}

func (f *promoteFixture) makeAgent(t *testing.T, handle string) dbgen.Agent {
	t.Helper()
	ctx := context.Background()
	a, err := f.ag.Create(ctx, f.owner.ID, service.AgentInput{
		WorkspaceID: f.wsRow.ID, RuntimeID: f.rtRow.ID, Handle: handle, Name: handle,
	})
	require.NoError(t, err)
	return a
}

func TestAppendUser_PersistsMentionsInContent(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "writer")

	m, runs, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer go", []string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	var c struct {
		Text     string   `json:"text"`
		Mentions []string `json:"mentions"`
	}
	require.NoError(t, json.Unmarshal(m.Content, &c))
	require.Equal(t, "@writer go", c.Text)
	require.Equal(t, []string{writer.ID.String()}, c.Mentions)
}

// helpers reused by every case
func (f *promoteFixture) markRunDone(t *testing.T, runID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, f.run.Complete(ctx, f.rtRow.ID, runID, "done", "", ""))
}

func (f *promoteFixture) latestRunForAgent(t *testing.T, agentID uuid.UUID) dbgen.AgentTaskQueue {
	t.Helper()
	ctx := context.Background()
	rows, err := f.q.ListRunsByCard(ctx, f.card.ID)
	require.NoError(t, err)
	for _, r := range rows {
		if r.AgentID == agentID {
			return r
		}
	}
	t.Fatalf("no run for agent %s", agentID)
	return dbgen.AgentTaskQueue{}
}

func TestPromoteQueued_CaseB_CrossAgent_PromotesMentionedAgent(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "writer")
	editor := f.makeAgent(t, "editor")

	// msg-1 @writer → active run
	_, runs1, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer hi", []string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)

	// msg-2 @editor → queued
	m2, runs2, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@editor next", []string{editor.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 0)

	// writer finishes
	f.markRunDone(t, runs1[0].RunID)

	// Expect: a new run exists for editor; msg-2 queued=false
	rows, err := f.q.ListRunsByCard(ctx, f.card.ID)
	require.NoError(t, err)
	var editorRun *dbgen.AgentTaskQueue
	for i := range rows {
		if rows[i].AgentID == editor.ID {
			editorRun = &rows[i]
			break
		}
	}
	require.NotNil(t, editorRun, "expected promote to enqueue editor run")
	require.NotNil(t, editor.RuntimeID)
	require.Equal(t, *editor.RuntimeID, editorRun.RuntimeID, "runtime must be editor's, not writer's")

	freshM2, err := f.q.GetMessage(ctx, m2.ID)
	require.NoError(t, err)
	var meta map[string]any
	require.NoError(t, json.Unmarshal(freshM2.Metadata, &meta))
	require.NotEqual(t, true, meta["queued"], "queued flag should be cleared after promote")
}

func TestPromoteQueued_CaseA_SameAgent_PromotesSameAgent(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "writer")

	_, runs1, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer one", []string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)

	m2, runs2, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer two", []string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 0)

	f.markRunDone(t, runs1[0].RunID)

	rows, err := f.q.ListRunsByCard(ctx, f.card.ID)
	require.NoError(t, err)
	writerRuns := 0
	for _, r := range rows {
		if r.AgentID == writer.ID {
			writerRuns++
		}
	}
	require.Equal(t, 2, writerRuns, "expected two writer runs after promote")

	freshM2, err := f.q.GetMessage(ctx, m2.ID)
	require.NoError(t, err)
	var meta map[string]any
	require.NoError(t, json.Unmarshal(freshM2.Metadata, &meta))
	require.NotEqual(t, true, meta["queued"])
}

func TestPromoteQueued_CaseF_SessionResumptionIsPerAgent(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "writer")
	editor := f.makeAgent(t, "editor")

	// Pre-history: complete a past editor run on this card with a known session id.
	_, runs0, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@editor warmup", []string{editor.ID.String()})
	require.NoError(t, err)
	require.NoError(t, f.run.Complete(ctx, f.rtRow.ID, runs0[0].RunID, "done", "", "EDITOR-SESSION-ABC"))

	// Now writer runs.
	_, runs1, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer go", []string{writer.ID.String()})
	require.NoError(t, err)
	require.NoError(t, f.run.Complete(ctx, f.rtRow.ID, runs1[0].RunID, "done", "", "WRITER-SESSION-XYZ"))

	// Queue @editor behind a fresh writer run.
	_, runs2, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer again", []string{writer.ID.String()})
	require.NoError(t, err)
	_, _, err = f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@editor next", []string{editor.ID.String()})
	require.NoError(t, err)

	// Finish writer; promote must dispatch editor with editor's prior session, not writer's.
	f.markRunDone(t, runs2[0].RunID)

	editorRun := f.latestRunForAgent(t, editor.ID)
	require.True(t, editorRun.SessionID.Valid)
	require.Equal(t, "EDITOR-SESSION-ABC", editorRun.SessionID.String,
		"promoted editor must resume editor's own session, not writer's")
}

func TestPromoteQueued_CaseC_MultiMention_SerializesAcrossRuns(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "writer")
	editor := f.makeAgent(t, "editor")
	reviewer := f.makeAgent(t, "reviewer")

	// msg-1 @writer active
	_, runs1, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer go", []string{writer.ID.String()})
	require.NoError(t, err)

	// msg-2 @editor @reviewer queued
	m2, runs2, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID,
		"@editor @reviewer look", []string{editor.ID.String(), reviewer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 0)

	// First promote: writer done → editor enqueued, queued still true
	f.markRunDone(t, runs1[0].RunID)

	editorRun := f.latestRunForAgent(t, editor.ID)
	require.NotNil(t, editor.RuntimeID)
	require.Equal(t, *editor.RuntimeID, editorRun.RuntimeID)

	mid, err := f.q.GetMessage(ctx, m2.ID)
	require.NoError(t, err)
	var meta1 map[string]any
	require.NoError(t, json.Unmarshal(mid.Metadata, &meta1))
	require.Equal(t, true, meta1["queued"], "queued must remain until all mentions are promoted")
	promoted1, _ := meta1["promoted_agents"].([]any)
	require.Len(t, promoted1, 1)
	require.Equal(t, editor.ID.String(), promoted1[0])

	// Second promote: editor done → reviewer enqueued, queued cleared
	f.markRunDone(t, editorRun.ID)

	reviewerRun := f.latestRunForAgent(t, reviewer.ID)
	require.NotNil(t, reviewer.RuntimeID)
	require.Equal(t, *reviewer.RuntimeID, reviewerRun.RuntimeID)

	final, err := f.q.GetMessage(ctx, m2.ID)
	require.NoError(t, err)
	var meta2 map[string]any
	require.NoError(t, json.Unmarshal(final.Metadata, &meta2))
	require.NotEqual(t, true, meta2["queued"], "queued must clear once all mentions are promoted")
	promoted2, _ := meta2["promoted_agents"].([]any)
	require.Len(t, promoted2, 2)
}

func TestPromoteQueued_CaseD_ArchivedAgent_ClearsQueuedWithoutRun(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "writer")
	doomed := f.makeAgent(t, "doomed")

	_, runs1, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer go", []string{writer.ID.String()})
	require.NoError(t, err)

	m2, _, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@doomed bye", []string{doomed.ID.String()})
	require.NoError(t, err)

	// Archive the mentioned agent before writer finishes; GetAgent will return
	// pgx.ErrNoRows for archived rows, so promoteQueued treats it as unavailable.
	require.NoError(t, f.q.ArchiveAgent(ctx, doomed.ID))

	f.markRunDone(t, runs1[0].RunID)

	rows, err := f.q.ListRunsByCard(ctx, f.card.ID)
	require.NoError(t, err)
	for _, r := range rows {
		require.NotEqual(t, doomed.ID, r.AgentID, "no run should be enqueued for archived agent")
	}

	final, err := f.q.GetMessage(ctx, m2.ID)
	require.NoError(t, err)
	var meta map[string]any
	require.NoError(t, json.Unmarshal(final.Metadata, &meta))
	require.NotEqual(t, true, meta["queued"], "queued must clear when all mentions are unavailable")
}

func TestPromoteQueued_CaseE_LegacyMessageFallback_UsesRunAgent(t *testing.T) {
	f := newPromoteFixture(t)
	ctx := context.Background()
	writer := f.makeAgent(t, "writer")

	// msg-1 @writer → active run
	_, runs1, err := f.msg.AppendUser(ctx, f.owner.ID, f.card.ID, "@writer one", []string{writer.ID.String()})
	require.NoError(t, err)

	// msg-2 simulating a legacy queued message: queued=true, no mentions in content.
	// We insert directly with the queries to bypass the new AppendUser persistence.
	legacyContent, _ := json.Marshal(map[string]any{"text": "legacy"})
	legacyMeta, _ := json.Marshal(map[string]any{"queued": true})
	ownerCopy := f.owner.ID
	m2, err := f.q.InsertUserMessage(ctx, dbgen.InsertUserMessageParams{
		TaskCardID:   f.card.ID,
		AuthorUserID: &ownerCopy,
		Content:      legacyContent,
		Metadata:     legacyMeta,
	})
	require.NoError(t, err)

	f.markRunDone(t, runs1[0].RunID)

	rows, err := f.q.ListRunsByCard(ctx, f.card.ID)
	require.NoError(t, err)
	writerRuns := 0
	for _, r := range rows {
		if r.AgentID == writer.ID {
			writerRuns++
		}
	}
	require.Equal(t, 2, writerRuns, "fallback should re-dispatch to run.AgentID (writer)")

	freshM2, err := f.q.GetMessage(ctx, m2.ID)
	require.NoError(t, err)
	var meta map[string]any
	require.NoError(t, json.Unmarshal(freshM2.Metadata, &meta))
	require.NotEqual(t, true, meta["queued"])
}
