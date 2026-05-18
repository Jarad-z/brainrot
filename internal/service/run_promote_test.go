//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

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
