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

func TestMessage_TwoMentionsCardSerialize_SecondMarkedQueued(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wm")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)

	// First @writer: enqueues a run
	m1, runs1, err := msgS.AppendUser(ctx, owner.ID, card.ID, "@writer hi", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs1, 1)
	require.NotEqual(t, "", m1.ID.String())

	// Second @writer while first still pending: must NOT enqueue,
	// but must succeed and mark message metadata.queued=true.
	m2, runs2, err := msgS.AppendUser(ctx, owner.ID, card.ID, "@writer again", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs2, 0)
	var meta map[string]any
	require.NoError(t, json.Unmarshal(m2.Metadata, &meta))
	require.Equal(t, true, meta["queued"])
}

func TestMessage_NoMentionsJustInserts(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	ctx := context.Background()

	u, _ := authS.Register(ctx, "u@nm", "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wnm")
	p, _ := pjS.Create(ctx, u.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, u.ID, p.ID, "T", "", 0)

	m, runs, err := msgS.AppendUser(ctx, u.ID, card.ID, "no mentions here", nil)
	require.NoError(t, err)
	require.Empty(t, runs)
	require.NotEqual(t, "", m.ID.String())
}
