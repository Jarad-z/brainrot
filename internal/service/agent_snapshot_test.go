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
	"github.com/zhangtema/brainrot/pkg/protocol"
)

// A1 — regression lock for the JSONB base64 bug. Before Phase 2, services
// did `json.Marshal(dbgen.Agent)`, which encoded the []byte-typed JSONB
// columns (CustomEnv, CustomArgs, MCPConfig, and now Skills) as base64
// strings on the wire. The daemon then unmarshalled into typed maps/slices
// and got empty values silently. Phase 2 introduced marshalAgentSnapshot
// to fix this; this test asserts the queue row's agent_snapshot column
// roundtrips into protocol.AgentSnapshot with all fields populated.
func TestAgentSnapshot_RoundtripsTypedFields(t *testing.T) {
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

	owner, _ := authS.Register(ctx, "o@snap", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wsnap")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, err := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W",
		CustomEnv:  map[string]string{"ANTHROPIC_BASE_URL": "https://x.example"},
		CustomArgs: []string{"--temperature", "0.5"},
		MCPConfig:  map[string]any{"servers": map[string]any{"foo": "bar"}},
		Skills: []service.SkillInput{
			{Name: "ship", Description: "ship PRs", Content: "# ship\nbody"},
		},
		PluginName: "writer-plugin",
	})
	require.NoError(t, err)

	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	card, _ := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)

	_, runs, err := msgS.AppendUser(ctx, owner.ID, card.ID, "@writer hi", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	// Read the snapshot bytes straight from the queue row, then unmarshal
	// into protocol.AgentSnapshot — which is exactly what the daemon does.
	var snapBytes []byte
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT agent_snapshot FROM agent_task_queue WHERE id = $1`,
		runs[0].RunID,
	).Scan(&snapBytes))

	var snap protocol.AgentSnapshot
	require.NoError(t, json.Unmarshal(snapBytes, &snap))

	require.Equal(t, ag.ID, snap.ID)
	require.Equal(t, "writer", snap.Handle)
	require.Equal(t, "https://x.example", snap.CustomEnv["ANTHROPIC_BASE_URL"],
		"CustomEnv must roundtrip as typed map, not base64 garbage")
	require.Equal(t, []string{"--temperature", "0.5"}, snap.CustomArgs)
	require.NotNil(t, snap.MCPConfig["servers"], "MCPConfig must roundtrip as typed map")
	require.Len(t, snap.Skills, 1)
	require.Equal(t, "ship", snap.Skills[0].Name)
	require.Equal(t, "# ship\nbody", snap.Skills[0].Content)
	require.Equal(t, "writer-plugin", snap.PluginName,
		"PluginName must round-trip through the JSONB snapshot column")
}
