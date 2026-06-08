//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/runscope"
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

// Proves the marketplace path: Bob in wsB can @-mention an agent that Alice
// published from wsA after Bob installs it. The enqueued run must route to
// Alice's runtime (the publisher's runtime, preserved on agent_install via FK
// to the source agent whose runtime_id is unchanged).
func TestMessage_AppendUser_AllowsInstalledAgent(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	mpS := service.NewMarketplace(pool, q, bus, wsS, agS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	msgS := service.NewMessage(pool, q, wsS, agS).WithBus(bus)

	alice := testdb.MakeUser(t, ctx, pool, "alice@x.com", "Alice")
	bob := testdb.MakeUser(t, ctx, pool, "bob@x.com", "Bob")
	wsA, err := wsS.Create(ctx, alice, "Alice WS", "alice-ws")
	require.NoError(t, err)
	wsB, err := wsS.Create(ctx, bob, "Bob WS", "bob-ws")
	require.NoError(t, err)
	runtimeA := testdb.MakeRuntime(t, ctx, pool, wsA.ID, alice, "alice-host")
	_ = testdb.MakeRuntime(t, ctx, pool, wsB.ID, bob, "bob-host")

	// Alice creates + publishes "reviewer"
	aliceAgent, err := agS.Create(ctx, alice, service.AgentInput{
		WorkspaceID:  wsA.ID,
		RuntimeID:    runtimeA,
		Handle:       "reviewer",
		Name:         "Reviewer",
		Instructions: "review code",
	})
	require.NoError(t, err)
	require.NoError(t, mpS.PublishAgent(ctx, aliceAgent.ID, alice, nil))

	// Bob installs Alice's agent into wsB (no alias)
	require.NoError(t, mpS.InstallAgent(ctx, aliceAgent.ID, wsB.ID, nil, bob))

	// Bob creates a project + task in wsB
	pjB, err := pjS.Create(ctx, bob, wsB.ID, "P", "")
	require.NoError(t, err)
	cardB, err := tkS.Create(ctx, bob, pjB.ID, "T", "", 0)
	require.NoError(t, err)

	// Bob @-mentions Alice's agent (by source agent ID) — must be allowed and
	// must enqueue on Alice's runtime.
	_, runs, err := msgS.AppendUser(ctx, bob, cardB.ID, "hi @reviewer", []string{aliceAgent.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1, "expected 1 enqueued run for installed agent mention")
	require.Equal(t, runtimeA, runs[0].RuntimeID, "enqueue must route to publisher's runtime")
	require.Equal(t, aliceAgent.ID, runs[0].AgentID, "enqueue must carry source agent ID")
}

// Negative sibling: Bob @-mentions an agent from wsA that he has NOT installed.
// Validation must reject (silently drop, no enqueue), proving ListAvailableAgents
// is actually the gate, not just a no-op.
func TestMessage_AppendUser_RejectsForeignAgentWithoutInstall(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	mpS := service.NewMarketplace(pool, q, bus, wsS, agS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	msgS := service.NewMessage(pool, q, wsS, agS).WithBus(bus)

	alice := testdb.MakeUser(t, ctx, pool, "alice@x.com", "Alice")
	bob := testdb.MakeUser(t, ctx, pool, "bob@x.com", "Bob")
	wsA, err := wsS.Create(ctx, alice, "Alice WS", "alice-ws")
	require.NoError(t, err)
	wsB, err := wsS.Create(ctx, bob, "Bob WS", "bob-ws")
	require.NoError(t, err)
	runtimeA := testdb.MakeRuntime(t, ctx, pool, wsA.ID, alice, "alice-host")
	_ = testdb.MakeRuntime(t, ctx, pool, wsB.ID, bob, "bob-host")

	// Alice publishes but Bob does NOT install.
	aliceAgent, err := agS.Create(ctx, alice, service.AgentInput{
		WorkspaceID: wsA.ID, RuntimeID: runtimeA, Handle: "reviewer", Name: "Reviewer",
		Instructions: "review code",
	})
	require.NoError(t, err)
	require.NoError(t, mpS.PublishAgent(ctx, aliceAgent.ID, alice, nil))

	pjB, err := pjS.Create(ctx, bob, wsB.ID, "P", "")
	require.NoError(t, err)
	cardB, err := tkS.Create(ctx, bob, pjB.ID, "T", "", 0)
	require.NoError(t, err)

	_, runs, err := msgS.AppendUser(ctx, bob, cardB.ID, "@reviewer hi", []string{aliceAgent.ID.String()})
	require.NoError(t, err, "AppendUser must succeed (message persists) but drop the mention silently")
	require.Empty(t, runs, "foreign uninstalled agent must NOT be enqueued")
}

// An "unbound" agent has runtime_id IS NULL — e.g. a freshly forked template
// agent in a workspace with no daemon yet. The dispatch guard in AppendUser must
// reject the WHOLE append with ErrAgentUnbound rather than write a queue row that
// can never be claimed (AgentTaskQueue.RuntimeID is NOT NULL).
//
// The normal agS.Create requires a runtime, so we insert the unbound agent row
// directly via q.CreateAgent with RuntimeID: nil. Because it's an own-workspace
// (non-archived) agent, ListAvailableAgents includes it, so the mention survives
// the allowed-set filter and actually reaches the runtime==nil guard.
func TestAppendUser_UnboundAgentRejected(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	ctx := context.Background()

	owner, err := authS.Register(ctx, "ghost-owner@m", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := wsS.Create(ctx, owner.ID, "W", "wghost")
	require.NoError(t, err)
	p, err := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner.ID, p.ID, "T", "", 0)
	require.NoError(t, err)

	// Insert an unbound agent directly: runtime_id IS NULL. JSONB defaults match
	// the column shapes — custom_env/mcp_config/hooks are objects, the rest arrays.
	unbound, err := q.CreateAgent(ctx, dbgen.CreateAgentParams{
		WorkspaceID:  w.ID,
		RuntimeID:    nil, // <- the whole point: agent has no daemon
		Handle:       "ghost",
		Name:         "Ghost",
		Description:  "",
		Instructions: "",
		CustomEnv:    []byte("{}"),
		CustomArgs:   []byte("[]"),
		McpConfig:    []byte("{}"),
		Skills:       []byte("[]"),
		Commands:     []byte("[]"),
		Subagents:    []byte("[]"),
		Hooks:        []byte("{}"),
	})
	require.NoError(t, err)
	require.Nil(t, unbound.RuntimeID, "agent must be genuinely unbound (runtime_id NULL) in the DB")

	// Mentioning the unbound agent must abort the whole append with ErrAgentUnbound.
	_, runs, err := msgS.AppendUser(ctx, owner.ID, card.ID, "hi @ghost", []string{unbound.ID.String()})
	require.Error(t, err)
	require.True(t, errors.Is(err, service.ErrAgentUnbound), "expected ErrAgentUnbound, got %v", err)
	require.Empty(t, runs)
}

// TestAppendUser_RunScopedToOtherProjectCard_Rejected proves the second
// cross-project leak vector is closed: a per-run agent PAT confined to project
// pA cannot post a message / dispatch a run onto a card in a DIFFERENT project
// pB, even though the caller has owner RBAC on pB's workspace. The mismatch must
// reject with ErrProjectScopeViolation BEFORE the RBAC check and BEFORE any
// enqueue (no mention needed). Maps to HTTP 403.
func TestAppendUser_RunScopedToOtherProjectCard_Rejected(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, uniqEmail("msg-scope-other"), "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wmsg-scope-other")
	pA, _ := pjS.Create(ctx, owner.ID, w.ID, "PA", "") // the run's project
	pB, _ := pjS.Create(ctx, owner.ID, w.ID, "PB", "") // foreign project
	cardB, _ := tkS.Create(ctx, owner.ID, pB.ID, "TB", "", 0)

	// Run is scoped to pA; targeting cardB (in pB) must reject.
	scoped := runscope.WithProject(ctx, pA.ID)
	_, _, err := msgS.AppendUser(scoped, owner.ID, cardB.ID, "go", nil)
	require.ErrorIs(t, err, service.ErrProjectScopeViolation)
}

// TestAppendUser_RunScopedToSameProjectCard_Allowed proves the guard does NOT
// fire when a per-run agent acts within its own project — posting to a sibling
// card in the same project the run is scoped to is allowed.
func TestAppendUser_RunScopedToSameProjectCard_Allowed(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, uniqEmail("msg-scope-same"), "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wmsg-scope-same")
	pA, _ := pjS.Create(ctx, owner.ID, w.ID, "PA", "") // the run's project
	// sibling card in the SAME project the run is scoped to
	cardA2, _ := tkS.Create(ctx, owner.ID, pA.ID, "TA2", "", 0)

	scoped := runscope.WithProject(ctx, pA.ID)
	_, _, err := msgS.AppendUser(scoped, owner.ID, cardA2.ID, "go", nil)
	require.NoError(t, err)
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
