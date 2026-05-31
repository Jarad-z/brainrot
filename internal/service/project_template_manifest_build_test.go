//go:build integration

package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestBuildManifest_FromProject(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	ws := NewWorkspace(pool, q)
	ag := NewAgent(pool, q, ws)
	pj := NewProject(pool, q, ws)
	tk := NewTask(pool, q, ws, pj)
	rt := NewRuntime(pool, q)
	auth := NewAuth(pool, q)
	msg := NewMessage(pool, q, ws, ag)
	pm := NewProjectMarketplace(pool, q, nil, ws, ag, pj)
	ctx := context.Background()

	owner, err := auth.Register(ctx, "bm@m", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := ws.Create(ctx, owner.ID, "W", "wbm")
	require.NoError(t, err)
	tok, _, err := rt.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	require.NoError(t, err)
	r, _, err := rt.Register(ctx, tok, "h", "linux", "amd64", "M")
	require.NoError(t, err)
	wr, err := ag.Create(ctx, owner.ID, AgentInput{WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W"})
	require.NoError(t, err)
	p, err := pj.Create(ctx, owner.ID, w.ID, "P", "d")
	require.NoError(t, err)
	card, err := tk.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)
	_, _, err = msg.AppendUser(ctx, owner.ID, card.ID, "go @writer", []string{wr.ID.String()})
	require.NoError(t, err)

	m, err := pm.buildManifest(ctx, p.ID)
	require.NoError(t, err)
	require.Len(t, m.Agents, 1)
	require.Equal(t, "writer", m.Agents[0].Handle)

	// Project.Create auto-provisions a kind='main' card (titled "<name> · 总管"
	// holding built-in Jeff). It snapshots into the manifest with no messages, so
	// filter it out and assert on the card this test actually created.
	var userCard *ManifestCard
	mainCards := 0
	for i := range m.Cards {
		if strings.HasSuffix(m.Cards[i].Title, "· 总管") {
			mainCards++
			continue
		}
		userCard = &m.Cards[i]
	}
	require.Equal(t, 1, mainCards, "exactly one auto-created main card")
	require.NotNil(t, userCard, "the test's own card must be in the manifest")
	require.Equal(t, "open", userCard.Status)
	require.Len(t, userCard.Messages, 1) // the user message

	// The user message's mentions must be remapped from uuid -> "writer".
	var uc map[string]any
	require.NoError(t, json.Unmarshal(userCard.Messages[0].Content, &uc))
	mentions, _ := uc["mentions"].([]any)
	require.Len(t, mentions, 1)
	require.Equal(t, "writer", mentions[0])

	// The serialized manifest must NOT leak secrets and must NOT carry the
	// raw agent UUID (it was remapped to the handle).
	canon, err := CanonicalManifestBytes(m)
	require.NoError(t, err)
	require.NotContains(t, string(canon), wr.ID.String(), "raw agent uuid must be remapped to handle")
	require.NotContains(t, string(canon), "ANTHROPIC_API_KEY")
	require.NotContains(t, string(canon), "custom_env")
	require.NotContains(t, string(canon), "mcp_config")
	// Queue metadata never travels into the manifest.
	require.NotContains(t, strings.ToLower(string(canon)), "promoted_agents")
	require.NotContains(t, strings.ToLower(string(canon)), "\"queued\"")
}
