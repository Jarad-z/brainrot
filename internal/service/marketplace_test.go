//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestMarketplace_PublishRequiresOwner(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	ws := service.NewWorkspace(pool, q)
	ag := service.NewAgent(pool, q, ws)
	mp := service.NewMarketplace(pool, q, bus, ws, ag)

	// Setup: alice owns workspace + runtime + agent
	alice := testdb.MakeUser(t, ctx, pool, "alice@x.com", "Alice")
	bob := testdb.MakeUser(t, ctx, pool, "bob@x.com", "Bob")
	wsA, err := ws.Create(ctx, alice, "Alice WS", "alice-ws")
	if err != nil {
		t.Fatalf("create ws: %v", err)
	}
	if err := ws.AddMember(ctx, wsA.ID, alice, bob, service.RoleEditor); err != nil {
		t.Fatalf("add member: %v", err)
	}
	runtimeA := testdb.MakeRuntime(t, ctx, pool, wsA.ID, alice, "alice-host")
	agent, err := ag.Create(ctx, alice, service.AgentInput{
		WorkspaceID: wsA.ID, RuntimeID: runtimeA, Handle: "reviewer", Name: "Reviewer",
		Instructions: "You review code.",
	})
	if err != nil {
		t.Fatalf("create agent: %v", err)
	}

	// Bob (not the publisher) tries to publish alice's agent
	if err := mp.PublishAgent(ctx, agent.ID, bob, nil); err != service.ErrForbidden {
		t.Fatalf("want ErrForbidden, got %v", err)
	}

	// Alice publishes — succeeds
	desc := "Strict code review agent"
	if err := mp.PublishAgent(ctx, agent.ID, alice, &desc); err != nil {
		t.Fatalf("publish: %v", err)
	}

	// Verify visible in search
	results, err := mp.SearchPublicAgents(ctx, "", 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].ID != agent.ID {
		t.Fatalf("expected 1 result = agent, got %+v", results)
	}
	if results[0].Description != "Strict code review agent" {
		t.Fatalf("description not set: %q", results[0].Description)
	}
}

func TestMarketplace_InstallHandleConflict(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	ws := service.NewWorkspace(pool, q)
	ag := service.NewAgent(pool, q, ws)
	mp := service.NewMarketplace(pool, q, bus, ws, ag)

	alice := testdb.MakeUser(t, ctx, pool, "alice@x.com", "Alice")
	bob := testdb.MakeUser(t, ctx, pool, "bob@x.com", "Bob")
	wsA, err := ws.Create(ctx, alice, "Alice WS", "alice-ws")
	if err != nil {
		t.Fatalf("create wsA: %v", err)
	}
	wsB, err := ws.Create(ctx, bob, "Bob WS", "bob-ws")
	if err != nil {
		t.Fatalf("create wsB: %v", err)
	}
	runtimeA := testdb.MakeRuntime(t, ctx, pool, wsA.ID, alice, "alice-host")
	runtimeB := testdb.MakeRuntime(t, ctx, pool, wsB.ID, bob, "bob-host")

	// Alice creates and publishes "reviewer"
	aliceAgent, err := ag.Create(ctx, alice, service.AgentInput{
		WorkspaceID: wsA.ID, RuntimeID: runtimeA, Handle: "reviewer", Name: "Reviewer",
		Instructions: "alice version",
	})
	if err != nil {
		t.Fatalf("create alice agent: %v", err)
	}
	if err := mp.PublishAgent(ctx, aliceAgent.ID, alice, nil); err != nil {
		t.Fatalf("publish: %v", err)
	}

	// Bob also has a local "reviewer" in his ws
	if _, err := ag.Create(ctx, bob, service.AgentInput{
		WorkspaceID: wsB.ID, RuntimeID: runtimeB, Handle: "reviewer", Name: "Bob's Reviewer",
		Instructions: "bob version",
	}); err != nil {
		t.Fatalf("create bob agent: %v", err)
	}

	// Bob tries to install alice's agent without alias -> conflict
	if err := mp.InstallAgent(ctx, aliceAgent.ID, wsB.ID, nil, bob); err != service.ErrHandleConflict {
		t.Fatalf("want ErrHandleConflict, got %v", err)
	}

	// Bob installs with alias -> succeeds
	alias := "alice-reviewer"
	if err := mp.InstallAgent(ctx, aliceAgent.ID, wsB.ID, &alias, bob); err != nil {
		t.Fatalf("install with alias: %v", err)
	}
}

func TestAgent_ListAvailableAgents_OwnAndInstalled(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	ws := service.NewWorkspace(pool, q)
	ag := service.NewAgent(pool, q, ws)
	mp := service.NewMarketplace(pool, q, bus, ws, ag)

	alice := testdb.MakeUser(t, ctx, pool, "alice@x.com", "Alice")
	bob := testdb.MakeUser(t, ctx, pool, "bob@x.com", "Bob")
	wsA, err := ws.Create(ctx, alice, "Alice WS", "alice-ws")
	if err != nil {
		t.Fatalf("create wsA: %v", err)
	}
	wsB, err := ws.Create(ctx, bob, "Bob WS", "bob-ws")
	if err != nil {
		t.Fatalf("create wsB: %v", err)
	}
	runtimeA := testdb.MakeRuntime(t, ctx, pool, wsA.ID, alice, "alice-host")
	runtimeB := testdb.MakeRuntime(t, ctx, pool, wsB.ID, bob, "bob-host")

	// Mark alice's runtime online (publisher's daemon is up). bob's runtime
	// stays offline so we can distinguish the two presence values in the
	// hydrated refs below.
	if _, err := pool.Exec(ctx, `UPDATE agent_runtime SET online = true WHERE id = $1`, runtimeA); err != nil {
		t.Fatalf("set runtimeA online: %v", err)
	}

	// Alice creates+publishes 1 agent
	aliceAgent, err := ag.Create(ctx, alice, service.AgentInput{
		WorkspaceID: wsA.ID, RuntimeID: runtimeA, Handle: "alice-r", Name: "Alice R",
		Instructions: "x",
	})
	if err != nil {
		t.Fatalf("create alice agent: %v", err)
	}
	if err := mp.PublishAgent(ctx, aliceAgent.ID, alice, nil); err != nil {
		t.Fatalf("publish: %v", err)
	}

	// Bob has 1 own agent + installs alice's
	if _, err := ag.Create(ctx, bob, service.AgentInput{
		WorkspaceID: wsB.ID, RuntimeID: runtimeB, Handle: "bob-own", Name: "Bob Own",
		Instructions: "y",
	}); err != nil {
		t.Fatalf("create bob agent: %v", err)
	}
	if err := mp.InstallAgent(ctx, aliceAgent.ID, wsB.ID, nil, bob); err != nil {
		t.Fatalf("install: %v", err)
	}

	refs, err := ag.ListAvailableAgents(ctx, wsB.ID, bob)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Fatalf("want 2 refs (own + install), got %d: %+v", len(refs), refs)
	}
	var own, installed int
	for _, r := range refs {
		if r.IsInstalled {
			installed++
			if r.EffectiveHandle != "alice-r" {
				t.Fatalf("install handle = %q, want alice-r", r.EffectiveHandle)
			}
			if r.InstallID == nil {
				t.Fatalf("installed ref missing InstallID")
			}
			// Installed agent's runtime lives in alice's workspace; the
			// hydrated RuntimeOnline must surface that even though it sits
			// outside bob's per-ws runtime view.
			if !r.RuntimeOnline {
				t.Fatalf("installed ref RuntimeOnline = false, want true (publisher daemon is up)")
			}
		} else {
			own++
			if r.EffectiveHandle != "bob-own" {
				t.Fatalf("own handle = %q, want bob-own", r.EffectiveHandle)
			}
			if r.RuntimeOnline {
				t.Fatalf("own ref RuntimeOnline = true, want false (bob's daemon is down)")
			}
		}
	}
	if own != 1 || installed != 1 {
		t.Fatalf("want 1 own + 1 installed, got own=%d installed=%d", own, installed)
	}
}
