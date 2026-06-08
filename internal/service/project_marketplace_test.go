//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// TestPublishAndPushVersion exercises the publish → freeze-version path:
// publishing is idempotent for a given source project, pushing a version writes
// an immutable manifest snapshot and advances latest_version_id in one tx, and a
// duplicate version string is rejected.
func TestPublishAndPushVersion(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()

	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	msgS := service.NewMessage(pool, q, wsS, agS).WithBus(bus)
	pm := service.NewProjectMarketplace(pool, q, bus, wsS, agS, pjS)

	owner := testdb.MakeUser(t, ctx, pool, "owner@x.com", "Owner")
	ws, err := wsS.Create(ctx, owner, "Owner WS", "owner-ws")
	require.NoError(t, err)
	runtime := testdb.MakeRuntime(t, ctx, pool, ws.ID, owner, "owner-host")

	// A bound writer agent + a project/card with one user message mentioning it,
	// so buildManifest has at least one agent + one message to freeze.
	writer, err := agS.Create(ctx, owner, service.AgentInput{
		WorkspaceID:  ws.ID,
		RuntimeID:    runtime,
		Handle:       "writer",
		Name:         "Writer",
		Instructions: "you write",
	})
	require.NoError(t, err)

	p, err := pjS.Create(ctx, owner, ws.ID, "My Project", "the source project")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner, p.ID, "Task", "", 0)
	require.NoError(t, err)
	_, _, err = msgS.AppendUser(ctx, owner, card.ID, "go @writer", []string{writer.ID.String()})
	require.NoError(t, err)

	// Publish creates the template shell.
	tpl, err := pm.PublishTemplate(ctx, p.ID, owner, "My Template", "desc")
	require.NoError(t, err)
	require.Equal(t, "My Template", tpl.Name)
	require.NotNil(t, tpl.SourceProjectID)
	require.Equal(t, p.ID, *tpl.SourceProjectID)
	require.Equal(t, "private", tpl.Visibility)

	// Push a version freezes the manifest and advances latest_version_id.
	ver, err := pm.PushTemplateVersion(ctx, tpl.ID, owner, "1.0.0")
	require.NoError(t, err)
	require.Len(t, ver.ChecksumSha256, 64)
	require.NotEmpty(t, ver.Manifest)

	got, err := q.GetProjectTemplate(ctx, tpl.ID)
	require.NoError(t, err)
	require.NotNil(t, got.LatestVersionID)
	require.Equal(t, ver.ID, *got.LatestVersionID)

	// Publish is idempotent for the same source project: same template row back.
	tpl2, err := pm.PublishTemplate(ctx, p.ID, owner, "X", "Y")
	require.NoError(t, err)
	require.Equal(t, tpl.ID, tpl2.ID)

	// Duplicate version string is rejected.
	_, err = pm.PushTemplateVersion(ctx, tpl.ID, owner, "1.0.0")
	require.Error(t, err)

	// ListByWorkspace surfaces the published template.
	list, err := pm.ListByWorkspace(ctx, ws.ID, owner)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, tpl.ID, list[0].ID)

	// SetVisibility flips public and stamps published_at.
	require.NoError(t, pm.SetVisibility(ctx, tpl.ID, owner, true))
	afterPub, err := q.GetProjectTemplate(ctx, tpl.ID)
	require.NoError(t, err)
	require.Equal(t, "public", afterPub.Visibility)
	require.NotNil(t, afterPub.PublishedAt)
}

// TestSearchAndGetPublicTemplate exercises the search (list) + public-detail
// path: a published+versioned+public template surfaces in search by name match,
// its detail view carries the agent count, card titles, and per-agent capability
// summary (skill names + descriptions only), and — critically — the IP boundary
// holds: agent instructions never appear anywhere in the serialized view.
func TestSearchAndGetPublicTemplate(t *testing.T) {
	ctx := context.Background()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()

	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	msgS := service.NewMessage(pool, q, wsS, agS).WithBus(bus)
	pm := service.NewProjectMarketplace(pool, q, bus, wsS, agS, pjS)

	owner := testdb.MakeUser(t, ctx, pool, "search-owner@x.com", "Search Owner")
	ws, err := wsS.Create(ctx, owner, "Search WS", "search-ws")
	require.NoError(t, err)
	runtime := testdb.MakeRuntime(t, ctx, pool, ws.ID, owner, "search-host")

	// The agent's instructions are a unique sentinel. The IP-boundary assertion
	// below proves this string never reaches the public view.
	const secretInstructions = "SECRET-INSTRUCTIONS-XYZ"
	writer, err := agS.Create(ctx, owner, service.AgentInput{
		WorkspaceID:  ws.ID,
		RuntimeID:    runtime,
		Handle:       "writer",
		Name:         "Writer",
		Instructions: secretInstructions,
		Skills: []service.SkillInput{
			{Name: "research", Description: "does research", Content: "SECRET-SKILL-CONTENT"},
		},
	})
	require.NoError(t, err)

	p, err := pjS.Create(ctx, owner, ws.ID, "Findable Project", "the source project")
	require.NoError(t, err)
	card, err := tkS.Create(ctx, owner, p.ID, "Write the report", "", 0)
	require.NoError(t, err)
	_, _, err = msgS.AppendUser(ctx, owner, card.ID, "go @writer", []string{writer.ID.String()})
	require.NoError(t, err)

	// Publish → push version → make public.
	tpl, err := pm.PublishTemplate(ctx, p.ID, owner, "Findable Template", "a template you can find")
	require.NoError(t, err)
	_, err = pm.PushTemplateVersion(ctx, tpl.ID, owner, "1.0.0")
	require.NoError(t, err)
	require.NoError(t, pm.SetVisibility(ctx, tpl.ID, owner, true))

	// Search by a name substring returns the template.
	results, err := pm.SearchPublicTemplates(ctx, "Find", 10, 0)
	require.NoError(t, err)
	var found *service.PublicTemplateView
	for i := range results {
		if results[i].ID == tpl.ID {
			found = &results[i]
			break
		}
	}
	require.NotNil(t, found, "published template should appear in search by name match")
	require.Equal(t, "Findable Template", found.Name)
	require.Equal(t, owner, found.PublisherID)

	// Detail view: agent count, agent handle, capability summary, versions.
	view, err := pm.GetPublicTemplate(ctx, tpl.ID)
	require.NoError(t, err)
	require.Equal(t, 1, view.AgentCount)
	require.Len(t, view.Agents, 1)
	require.Equal(t, "writer", view.Agents[0].Handle)
	require.Equal(t, "Writer", view.Agents[0].Name)
	require.GreaterOrEqual(t, len(view.Versions), 1)
	require.Contains(t, view.CardTitles, "Write the report")

	// The skill summary projects name + description, never content.
	require.Len(t, view.Agents[0].Skills, 1)
	require.Equal(t, "research", view.Agents[0].Skills[0].Name)
	require.Equal(t, "does research", view.Agents[0].Skills[0].Description)

	// IP boundary: marshal the whole view and assert no instructions / skill
	// content leak through any field.
	raw, err := json.Marshal(view)
	require.NoError(t, err)
	require.NotContains(t, string(raw), secretInstructions, "agent instructions must not leak into the public view")
	require.NotContains(t, string(raw), "SECRET-SKILL-CONTENT", "skill content must not leak into the public view")

	// Empty slices serialize as [] (not null) so the frontend can iterate.
	require.Contains(t, string(raw), `"commands":[]`)
	require.Contains(t, string(raw), `"subagents":[]`)

	// A private (or nonexistent) template is not visible via the public detail.
	require.NoError(t, pm.SetVisibility(ctx, tpl.ID, owner, false))
	_, err = pm.GetPublicTemplate(ctx, tpl.ID)
	require.ErrorIs(t, err, service.ErrTemplateNotPublic)
	_, err = pm.GetPublicTemplate(ctx, uuid.New())
	require.ErrorIs(t, err, service.ErrTemplateNotPublic)
}

// forkServices bundles the service set the fork tests reuse.
type forkServices struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	wsS  *service.Workspace
	agS  *service.Agent
	pjS  *service.Project
	tkS  *service.Task
	msgS *service.Message
	run  *service.Run
	pm   *service.ProjectMarketplace
}

func newForkServices(t *testing.T) forkServices {
	t.Helper()
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	bus := events.NewBus()
	wsS := service.NewWorkspace(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	msgS := service.NewMessage(pool, q, wsS, agS).WithBus(bus)
	run := service.NewRun(pool, q).WithBus(bus)
	pm := service.NewProjectMarketplace(pool, q, bus, wsS, agS, pjS)
	return forkServices{pool: pool, q: q, wsS: wsS, agS: agS, pjS: pjS, tkS: tkS, msgS: msgS, run: run, pm: pm}
}

// makePublicTemplate publishes the given project as a public, versioned
// template and returns the template id.
func (fs forkServices) makePublicTemplate(t *testing.T, ctx context.Context, projID, owner uuid.UUID, name string) uuid.UUID {
	t.Helper()
	tpl, err := fs.pm.PublishTemplate(ctx, projID, owner, name, "desc")
	require.NoError(t, err)
	_, err = fs.pm.PushTemplateVersion(ctx, tpl.ID, owner, "1.0.0")
	require.NoError(t, err)
	require.NoError(t, fs.pm.SetVisibility(ctx, tpl.ID, owner, true))
	return tpl.ID
}

// nonManagerCards drops the auto-created project main card from a cloned card
// list. Project.Create provisions one kind='main' card titled "<name> · 总管"
// holding built-in Jeff; that card snapshots into the template and forks (it
// comes back kind='normal' in the fork — re-establishing main-ness is a
// separate follow-up). The fork tests assert on the user-authored cards, so we
// filter the manager card by its "· 总管" title suffix.
func nonManagerCards(cards []dbgen.TaskCard) []dbgen.TaskCard {
	out := make([]dbgen.TaskCard, 0, len(cards))
	for _, c := range cards {
		if strings.HasSuffix(c.Title, "· 总管") {
			continue
		}
		out = append(out, c)
	}
	return out
}

// countForks reads project_fork directly (no generated reader for it) and
// returns how many fork rows point at the given target project.
func countForks(t *testing.T, ctx context.Context, pool *pgxpool.Pool, targetProjID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT count(*) FROM project_fork WHERE target_project_id = $1`, targetProjID).Scan(&n))
	return n
}

// TestForkTemplate_FullRoundTrip publishes a source project (agent + card + a
// user message AND a real agent reply on a backing run) and forks it into a
// DIFFERENT workspace that has its own daemon. It asserts the clone is complete
// and re-grounded: new project + card, cloned user + agent messages, mentions
// remapped to the NEW agent id, the cloned agent bound to the target's runtime,
// the synthetic run terminal (status=done, cloned_from_history, session NULL),
// and a project_fork row recorded.
func TestForkTemplate_FullRoundTrip(t *testing.T) {
	ctx := context.Background()
	fs := newForkServices(t)

	// --- Source workspace with a daemon, an agent, a card, and history. ---
	srcOwner := testdb.MakeUser(t, ctx, fs.pool, "fork-src@x.com", "Src Owner")
	srcWS, err := fs.wsS.Create(ctx, srcOwner, "Src WS", "fork-src-ws")
	require.NoError(t, err)
	srcRuntime := testdb.MakeRuntime(t, ctx, fs.pool, srcWS.ID, srcOwner, "src-host")

	writer, err := fs.agS.Create(ctx, srcOwner, service.AgentInput{
		WorkspaceID: srcWS.ID, RuntimeID: srcRuntime, Handle: "writer", Name: "Writer",
		Instructions: "you write",
	})
	require.NoError(t, err)

	srcProj, err := fs.pjS.Create(ctx, srcOwner, srcWS.ID, "Src Project", "the source")
	require.NoError(t, err)
	srcCard, err := fs.tkS.Create(ctx, srcOwner, srcProj.ID, "Write the report", "summ", 0)
	require.NoError(t, err)

	// User message @writer enqueues a run; the agent then replies on that run.
	_, runs, err := fs.msgS.AppendUser(ctx, srcOwner, srcCard.ID, "go @writer", []string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	_, err = fs.run.AppendAgentMessage(ctx, srcRuntime, runs[0].RunID, 1, map[string]any{
		"type": "assistant_text", "text": "on it",
	})
	require.NoError(t, err)
	require.NoError(t, fs.run.Complete(ctx, srcRuntime, runs[0].RunID, "done", "", "SRC-SESSION"))

	tplID := fs.makePublicTemplate(t, ctx, srcProj.ID, srcOwner, "Round Trip Template")

	// --- Target workspace (different owner) with its own daemon. ---
	tgtOwner := testdb.MakeUser(t, ctx, fs.pool, "fork-tgt@x.com", "Tgt Owner")
	tgtWS, err := fs.wsS.Create(ctx, tgtOwner, "Tgt WS", "fork-tgt-ws")
	require.NoError(t, err)
	tgtRuntime := testdb.MakeRuntime(t, ctx, fs.pool, tgtWS.ID, tgtOwner, "tgt-host")

	// --- Fork. ---
	newProj, err := fs.pm.ForkTemplate(ctx, tplID, tgtWS.ID, tgtOwner, nil)
	require.NoError(t, err)
	require.Equal(t, tgtWS.ID, newProj.WorkspaceID)
	require.Equal(t, "Src Project", newProj.Name)

	// New project lives in the target ws.
	projs, err := fs.q.ListProjectsByWorkspace(ctx, tgtWS.ID)
	require.NoError(t, err)
	require.Len(t, projs, 1)
	require.Equal(t, newProj.ID, projs[0].ID)

	// The cloned "writer" exists in the target ws, bound to the target's runtime.
	tgtAgents, err := fs.q.ListAgentsByWorkspace(ctx, tgtWS.ID)
	require.NoError(t, err)
	require.Len(t, tgtAgents, 1)
	newWriter := tgtAgents[0]
	require.Equal(t, "writer", newWriter.Handle)
	require.NotEqual(t, writer.ID, newWriter.ID, "cloned agent must be a fresh row")
	require.NotNil(t, newWriter.RuntimeID)
	require.Equal(t, tgtRuntime, *newWriter.RuntimeID, "cloned agent must bind to target's runtime")

	// One cloned card. The source project's auto-created main card ("· 总管")
	// also snapshots and forks (it comes back as kind='normal' in the fork —
	// re-establishing main-ness is a separate follow-up), so filter it out to
	// assert on the user-authored card this test cares about.
	allCards, err := fs.q.ListTaskCardsForClone(ctx, newProj.ID)
	require.NoError(t, err)
	cards := nonManagerCards(allCards)
	require.Len(t, cards, 1)
	require.Equal(t, "Write the report", cards[0].Title)
	require.Equal(t, "open", cards[0].Status, "cloned cards start open")

	// Messages cloned in order: user message + agent reply.
	msgs, err := fs.q.ListMessagesByCard(ctx, cards[0].ID)
	require.NoError(t, err)
	require.Len(t, msgs, 2)

	var userMsg, agentMsg *dbgen.Message
	for i := range msgs {
		switch msgs[i].Role {
		case "user":
			userMsg = &msgs[i]
		case "agent":
			agentMsg = &msgs[i]
		}
	}
	require.NotNil(t, userMsg, "user message must clone")
	require.NotNil(t, agentMsg, "agent message must clone")

	// The user message's mentions are remapped to the NEW writer id.
	var uc map[string]any
	require.NoError(t, json.Unmarshal(userMsg.Content, &uc))
	mentions, _ := uc["mentions"].([]any)
	require.Len(t, mentions, 1)
	require.Equal(t, newWriter.ID.String(), mentions[0], "mention must remap to new agent id")
	require.NotEqual(t, writer.ID.String(), mentions[0], "mention must not keep the source agent id")

	// The agent message is authored by the new writer and backed by a synthetic run.
	require.NotNil(t, agentMsg.AuthorAgentID)
	require.Equal(t, newWriter.ID, *agentMsg.AuthorAgentID)
	require.NotNil(t, agentMsg.TaskRunID, "cloned agent message must reference a run")

	run, err := fs.q.GetRun(ctx, *agentMsg.TaskRunID)
	require.NoError(t, err)
	require.Equal(t, "done", run.Status, "synthetic run must be terminal")
	require.False(t, run.SessionID.Valid, "synthetic run must have no session id")
	var runMeta map[string]any
	require.NoError(t, json.Unmarshal(run.Metadata, &runMeta))
	require.Equal(t, true, runMeta["cloned_from_history"])
	require.Equal(t, newWriter.ID, run.AgentID)
	require.Equal(t, tgtRuntime, run.RuntimeID)

	// A project_fork row records provenance.
	require.Equal(t, 1, countForks(t, ctx, fs.pool, newProj.ID))
}

// TestForkTemplate_BindingPaths exercises the 0 / 1 / N runtime binding rule:
// zero runtimes → cloned agents unbound (and agent history skipped); one runtime
// → bound to it; two runtimes → bound to the OLDEST.
func TestForkTemplate_BindingPaths(t *testing.T) {
	ctx := context.Background()
	fs := newForkServices(t)

	// Source ws + agent + card + a user message AND an agent reply, so there is
	// agent history that the 0-runtime fork must gracefully skip.
	srcOwner := testdb.MakeUser(t, ctx, fs.pool, "bind-src@x.com", "Src")
	srcWS, err := fs.wsS.Create(ctx, srcOwner, "Bind Src", "bind-src-ws")
	require.NoError(t, err)
	srcRuntime := testdb.MakeRuntime(t, ctx, fs.pool, srcWS.ID, srcOwner, "bind-src-host")
	writer, err := fs.agS.Create(ctx, srcOwner, service.AgentInput{
		WorkspaceID: srcWS.ID, RuntimeID: srcRuntime, Handle: "writer", Name: "Writer",
	})
	require.NoError(t, err)
	srcProj, err := fs.pjS.Create(ctx, srcOwner, srcWS.ID, "Bind Project", "")
	require.NoError(t, err)
	srcCard, err := fs.tkS.Create(ctx, srcOwner, srcProj.ID, "Card", "", 0)
	require.NoError(t, err)
	_, runs, err := fs.msgS.AppendUser(ctx, srcOwner, srcCard.ID, "go @writer", []string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	_, err = fs.run.AppendAgentMessage(ctx, srcRuntime, runs[0].RunID, 1, map[string]any{"type": "assistant_text", "text": "ok"})
	require.NoError(t, err)
	require.NoError(t, fs.run.Complete(ctx, srcRuntime, runs[0].RunID, "done", "", "S"))

	tplID := fs.makePublicTemplate(t, ctx, srcProj.ID, srcOwner, "Bind Template")

	// --- 0 runtimes: cloned agent unbound; agent history skipped; fork succeeds. ---
	zeroOwner := testdb.MakeUser(t, ctx, fs.pool, "bind-zero@x.com", "Zero")
	zeroWS, err := fs.wsS.Create(ctx, zeroOwner, "Zero WS", "bind-zero-ws")
	require.NoError(t, err)
	zeroProj, err := fs.pm.ForkTemplate(ctx, tplID, zeroWS.ID, zeroOwner, nil)
	require.NoError(t, err)
	zeroAgents, err := fs.q.ListAgentsByWorkspace(ctx, zeroWS.ID)
	require.NoError(t, err)
	require.Len(t, zeroAgents, 1)
	require.Nil(t, zeroAgents[0].RuntimeID, "0-runtime fork must leave cloned agents unbound")
	zeroAllCards, err := fs.q.ListTaskCardsForClone(ctx, zeroProj.ID)
	require.NoError(t, err)
	zeroCards := nonManagerCards(zeroAllCards)
	require.Len(t, zeroCards, 1)
	zeroMsgs, err := fs.q.ListMessagesByCard(ctx, zeroCards[0].ID)
	require.NoError(t, err)
	for _, mm := range zeroMsgs {
		require.NotEqual(t, "agent", mm.Role, "unbound fork must skip agent history")
	}
	require.NotEmpty(t, zeroMsgs, "user history still clones with no runtime")

	// --- 1 runtime: bound to it. ---
	oneOwner := testdb.MakeUser(t, ctx, fs.pool, "bind-one@x.com", "One")
	oneWS, err := fs.wsS.Create(ctx, oneOwner, "One WS", "bind-one-ws")
	require.NoError(t, err)
	oneRuntime := testdb.MakeRuntime(t, ctx, fs.pool, oneWS.ID, oneOwner, "one-host")
	oneProj, err := fs.pm.ForkTemplate(ctx, tplID, oneWS.ID, oneOwner, nil)
	require.NoError(t, err)
	oneAgents, err := fs.q.ListAgentsByWorkspace(ctx, oneWS.ID)
	require.NoError(t, err)
	require.Len(t, oneAgents, 1)
	require.NotNil(t, oneAgents[0].RuntimeID)
	require.Equal(t, oneRuntime, *oneAgents[0].RuntimeID)
	_ = oneProj

	// --- 2 runtimes: bound to the OLDEST (earliest created_at). ---
	twoOwner := testdb.MakeUser(t, ctx, fs.pool, "bind-two@x.com", "Two")
	twoWS, err := fs.wsS.Create(ctx, twoOwner, "Two WS", "bind-two-ws")
	require.NoError(t, err)
	// Insert two runtimes with explicit, distinct created_at so "oldest" is
	// unambiguous regardless of insertion timing. The unique (workspace,user)
	// index means each runtime needs a distinct user, so make a second user.
	twoUser2 := testdb.MakeUser(t, ctx, fs.pool, "bind-two2@x.com", "Two2")
	var oldRuntime, newRuntime uuid.UUID
	require.NoError(t, fs.pool.QueryRow(ctx, `
		INSERT INTO agent_runtime (workspace_id, user_id, name, host, os, arch, secret_hash, capacity, created_at)
		VALUES ($1, $2, 'old', 'h', 'linux', 'amd64', 'x', 8, now() - interval '1 hour')
		RETURNING id`, twoWS.ID, twoOwner).Scan(&oldRuntime))
	require.NoError(t, fs.pool.QueryRow(ctx, `
		INSERT INTO agent_runtime (workspace_id, user_id, name, host, os, arch, secret_hash, capacity, created_at)
		VALUES ($1, $2, 'new', 'h', 'linux', 'amd64', 'x', 8, now())
		RETURNING id`, twoWS.ID, twoUser2).Scan(&newRuntime))
	twoProj, err := fs.pm.ForkTemplate(ctx, tplID, twoWS.ID, twoOwner, nil)
	require.NoError(t, err)
	twoAgents, err := fs.q.ListAgentsByWorkspace(ctx, twoWS.ID)
	require.NoError(t, err)
	require.Len(t, twoAgents, 1)
	require.NotNil(t, twoAgents[0].RuntimeID)
	require.Equal(t, oldRuntime, *twoAgents[0].RuntimeID, "must bind to the oldest runtime")
	require.NotEqual(t, newRuntime, *twoAgents[0].RuntimeID)
	_ = twoProj
}

// TestForkTemplate_HandleConflict forks a template whose agent handle ("writer")
// already exists in the target ws. The cloned agent must get a suffixed handle
// ("writer-2"), and the cloned card's mention must point at the NEW writer-2 id,
// not the pre-existing "writer".
func TestForkTemplate_HandleConflict(t *testing.T) {
	ctx := context.Background()
	fs := newForkServices(t)

	// Source ws with a "writer" agent + a card mentioning it.
	srcOwner := testdb.MakeUser(t, ctx, fs.pool, "hc-src@x.com", "Src")
	srcWS, err := fs.wsS.Create(ctx, srcOwner, "HC Src", "hc-src-ws")
	require.NoError(t, err)
	srcRuntime := testdb.MakeRuntime(t, ctx, fs.pool, srcWS.ID, srcOwner, "hc-src-host")
	srcWriter, err := fs.agS.Create(ctx, srcOwner, service.AgentInput{
		WorkspaceID: srcWS.ID, RuntimeID: srcRuntime, Handle: "writer", Name: "Writer",
	})
	require.NoError(t, err)
	srcProj, err := fs.pjS.Create(ctx, srcOwner, srcWS.ID, "HC Project", "")
	require.NoError(t, err)
	srcCard, err := fs.tkS.Create(ctx, srcOwner, srcProj.ID, "Card", "", 0)
	require.NoError(t, err)
	_, _, err = fs.msgS.AppendUser(ctx, srcOwner, srcCard.ID, "go @writer", []string{srcWriter.ID.String()})
	require.NoError(t, err)

	tplID := fs.makePublicTemplate(t, ctx, srcProj.ID, srcOwner, "HC Template")

	// Target ws ALREADY has a "writer" agent.
	tgtOwner := testdb.MakeUser(t, ctx, fs.pool, "hc-tgt@x.com", "Tgt")
	tgtWS, err := fs.wsS.Create(ctx, tgtOwner, "HC Tgt", "hc-tgt-ws")
	require.NoError(t, err)
	tgtRuntime := testdb.MakeRuntime(t, ctx, fs.pool, tgtWS.ID, tgtOwner, "hc-tgt-host")
	preExisting, err := fs.agS.Create(ctx, tgtOwner, service.AgentInput{
		WorkspaceID: tgtWS.ID, RuntimeID: tgtRuntime, Handle: "writer", Name: "Pre-existing",
	})
	require.NoError(t, err)

	newProj, err := fs.pm.ForkTemplate(ctx, tplID, tgtWS.ID, tgtOwner, nil)
	require.NoError(t, err)

	// Target now has two agents: the pre-existing "writer" and cloned "writer-2".
	tgtAgents, err := fs.q.ListAgentsByWorkspace(ctx, tgtWS.ID)
	require.NoError(t, err)
	require.Len(t, tgtAgents, 2)
	var cloned *dbgen.Agent
	for i := range tgtAgents {
		if tgtAgents[i].ID != preExisting.ID {
			cloned = &tgtAgents[i]
		}
	}
	require.NotNil(t, cloned)
	require.Equal(t, "writer-2", cloned.Handle, "cloned handle must be suffixed past the conflict")

	// The cloned card's mention must point at writer-2, NOT the pre-existing writer.
	allCards, err := fs.q.ListTaskCardsForClone(ctx, newProj.ID)
	require.NoError(t, err)
	cards := nonManagerCards(allCards)
	require.Len(t, cards, 1)
	msgs, err := fs.q.ListMessagesByCard(ctx, cards[0].ID)
	require.NoError(t, err)
	require.Len(t, msgs, 1)
	var uc map[string]any
	require.NoError(t, json.Unmarshal(msgs[0].Content, &uc))
	mentions, _ := uc["mentions"].([]any)
	require.Len(t, mentions, 1)
	require.Equal(t, cloned.ID.String(), mentions[0], "mention must point at the cloned writer-2")
	require.NotEqual(t, preExisting.ID.String(), mentions[0], "mention must not point at the pre-existing writer")
}

// TestForkedHistoryIsInert is the primary Task 12 proof: cloned chat history is
// INERT to the daemon (the synthetic terminal runs are never claimed), yet the
// forked card is fully alive — a real new @mention enqueues a fresh run with a
// freshly minted session, untouched by the dead cloned history.
func TestForkedHistoryIsInert(t *testing.T) {
	ctx := context.Background()
	fs := newForkServices(t)

	// --- Source ws + daemon + agent + a card with a real agent reply, so the
	// fork creates >=1 synthetic (cloned_from_history) run. ---
	srcOwner := testdb.MakeUser(t, ctx, fs.pool, "inert-src@x.com", "Src")
	srcWS, err := fs.wsS.Create(ctx, srcOwner, "Inert Src", "inert-src-ws")
	require.NoError(t, err)
	srcRuntime := testdb.MakeRuntime(t, ctx, fs.pool, srcWS.ID, srcOwner, "inert-src-host")
	writer, err := fs.agS.Create(ctx, srcOwner, service.AgentInput{
		WorkspaceID: srcWS.ID, RuntimeID: srcRuntime, Handle: "writer", Name: "Writer",
		Instructions: "you write",
	})
	require.NoError(t, err)
	srcProj, err := fs.pjS.Create(ctx, srcOwner, srcWS.ID, "Inert Project", "src")
	require.NoError(t, err)
	srcCard, err := fs.tkS.Create(ctx, srcOwner, srcProj.ID, "Write the report", "summ", 0)
	require.NoError(t, err)
	_, runs, err := fs.msgS.AppendUser(ctx, srcOwner, srcCard.ID, "go @writer", []string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	_, err = fs.run.AppendAgentMessage(ctx, srcRuntime, runs[0].RunID, 1, map[string]any{
		"type": "assistant_text", "text": "on it",
	})
	require.NoError(t, err)
	require.NoError(t, fs.run.Complete(ctx, srcRuntime, runs[0].RunID, "done", "", "SRC-SESSION"))

	tplID := fs.makePublicTemplate(t, ctx, srcProj.ID, srcOwner, "Inert Template")

	// --- Target ws WITH a daemon (runtime) so agent history clones. ---
	tgtOwner := testdb.MakeUser(t, ctx, fs.pool, "inert-tgt@x.com", "Tgt")
	tgtWS, err := fs.wsS.Create(ctx, tgtOwner, "Inert Tgt", "inert-tgt-ws")
	require.NoError(t, err)
	tgtRuntime := testdb.MakeRuntime(t, ctx, fs.pool, tgtWS.ID, tgtOwner, "inert-tgt-host")

	newProj, err := fs.pm.ForkTemplate(ctx, tplID, tgtWS.ID, tgtOwner, nil)
	require.NoError(t, err)

	allCards, err := fs.q.ListTaskCardsForClone(ctx, newProj.ID)
	require.NoError(t, err)
	cards := nonManagerCards(allCards)
	require.Len(t, cards, 1)
	forkedCardID := cards[0].ID

	// Sanity: the fork really did produce a synthetic terminal run on this card
	// (otherwise "claim returns zero" would be vacuously true).
	forkedRuns, err := fs.q.ListRunsByCard(ctx, forkedCardID)
	require.NoError(t, err)
	require.Len(t, forkedRuns, 1, "fork must have created exactly the synthetic run")
	require.Equal(t, "done", forkedRuns[0].Status, "cloned run must be terminal")
	require.False(t, forkedRuns[0].SessionID.Valid, "cloned run must have no session")

	// === Assertion 1: the daemon NEVER claims cloned history. ===
	// ClaimPendingTasks filters status='pending'; the synthetic run is 'done',
	// so the target runtime claims ZERO tasks.
	claimed, err := fs.q.ClaimPendingTasks(ctx, dbgen.ClaimPendingTasksParams{
		RuntimeID: tgtRuntime, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, claimed, 0, "daemon must never claim cloned (terminal) history")

	// === Assertion 2: a real new run STILL enqueues on the forked card. ===
	// Get the cloned writer in the target ws and @mention it on the forked card.
	tgtAgents, err := fs.q.ListAgentsByWorkspace(ctx, tgtWS.ID)
	require.NoError(t, err)
	require.Len(t, tgtAgents, 1)
	clonedWriter := tgtAgents[0]
	require.Equal(t, "writer", clonedWriter.Handle)

	_, newRuns, err := fs.msgS.AppendUser(ctx, tgtOwner, forkedCardID, "continue @writer", []string{clonedWriter.ID.String()})
	require.NoError(t, err)
	require.Len(t, newRuns, 1, "a real new mention must enqueue exactly one run despite the synthetic terminal run on the card")
	require.Equal(t, clonedWriter.ID, newRuns[0].AgentID)
	require.Equal(t, tgtRuntime, newRuns[0].RuntimeID)

	// === Assertion 3: the new run is fresh — Valid, non-empty session, and NOT
	// reusing any cloned-history session (cloned runs have NULL session). ===
	newRun, err := fs.q.GetRun(ctx, newRuns[0].RunID)
	require.NoError(t, err)
	require.Equal(t, "pending", newRun.Status, "the real new run must be claimable (pending)")
	require.True(t, newRun.SessionID.Valid, "the new run must carry a freshly minted session")
	require.NotEmpty(t, newRun.SessionID.String, "the new run's session must be non-empty")
	require.NotEqual(t, newRun.ID, forkedRuns[0].ID, "the new run must be a distinct row from the synthetic one")

	// And the new run IS now claimable by the daemon (the synthetic one still is
	// not): claiming returns exactly the fresh run, never the cloned one.
	claimed2, err := fs.q.ClaimPendingTasks(ctx, dbgen.ClaimPendingTasksParams{
		RuntimeID: tgtRuntime, Limit: 10,
	})
	require.NoError(t, err)
	require.Len(t, claimed2, 1, "only the fresh run is claimable; the synthetic run is still inert")
	require.Equal(t, newRun.ID, claimed2[0].ID, "the claimed task must be the fresh run, not the cloned one")
}

// TestForkedAuthorshipAndOrdering closes three review-flagged coverage gaps in
// ForkTemplate/buildManifest: (1) agent authorship survives the freeze->fork
// round trip via the manifest @handle (and an agent that authored a reply is
// cloned even when it isn't the only mention); (2) 2+ agent messages sharing one
// source run collapse to ONE synthetic run after fork; (3) multi-card history
// keeps per-card ordering with no cross-card mixing.
func TestForkedAuthorshipAndOrdering(t *testing.T) {
	ctx := context.Background()
	fs := newForkServices(t)

	srcOwner := testdb.MakeUser(t, ctx, fs.pool, "auth-src@x.com", "Src")
	srcWS, err := fs.wsS.Create(ctx, srcOwner, "Auth Src", "auth-src-ws")
	require.NoError(t, err)
	srcRuntime := testdb.MakeRuntime(t, ctx, fs.pool, srcWS.ID, srcOwner, "auth-src-host")

	writer, err := fs.agS.Create(ctx, srcOwner, service.AgentInput{
		WorkspaceID: srcWS.ID, RuntimeID: srcRuntime, Handle: "writer", Name: "Writer",
		Instructions: "you write",
	})
	require.NoError(t, err)
	editor, err := fs.agS.Create(ctx, srcOwner, service.AgentInput{
		WorkspaceID: srcWS.ID, RuntimeID: srcRuntime, Handle: "editor", Name: "Editor",
		Instructions: "you edit",
	})
	require.NoError(t, err)

	srcProj, err := fs.pjS.Create(ctx, srcOwner, srcWS.ID, "Auth Project", "src")
	require.NoError(t, err)

	// --- Card A: user @writer, then writer emits TWO agent messages on ONE run
	// (assistant_text seq=1, tool_use seq=2). This exercises gap 2. ---
	cardA, err := fs.tkS.Create(ctx, srcOwner, srcProj.ID, "Card A", "card a summ", 0)
	require.NoError(t, err)
	_, runsA, err := fs.msgS.AppendUser(ctx, srcOwner, cardA.ID, "alpha @writer", []string{writer.ID.String()})
	require.NoError(t, err)
	require.Len(t, runsA, 1)
	_, err = fs.run.AppendAgentMessage(ctx, srcRuntime, runsA[0].RunID, 1, map[string]any{
		"type": "assistant_text", "text": "writer-msg-1",
	})
	require.NoError(t, err)
	_, err = fs.run.AppendAgentMessage(ctx, srcRuntime, runsA[0].RunID, 2, map[string]any{
		"type": "tool_use", "text": "writer-msg-2",
	})
	require.NoError(t, err)
	require.NoError(t, fs.run.Complete(ctx, srcRuntime, runsA[0].RunID, "done", "", "A-SESSION"))

	// --- Card B: user @editor, editor replies. Distinct content from A, and a
	// second authoring agent so gap 1 covers "an agent that only authored". ---
	cardB, err := fs.tkS.Create(ctx, srcOwner, srcProj.ID, "Card B", "card b summ", 1)
	require.NoError(t, err)
	_, runsB, err := fs.msgS.AppendUser(ctx, srcOwner, cardB.ID, "bravo @editor", []string{editor.ID.String()})
	require.NoError(t, err)
	require.Len(t, runsB, 1)
	_, err = fs.run.AppendAgentMessage(ctx, srcRuntime, runsB[0].RunID, 1, map[string]any{
		"type": "assistant_text", "text": "editor-msg-1",
	})
	require.NoError(t, err)
	require.NoError(t, fs.run.Complete(ctx, srcRuntime, runsB[0].RunID, "done", "", "B-SESSION"))

	tplID := fs.makePublicTemplate(t, ctx, srcProj.ID, srcOwner, "Auth Template")

	// --- Target ws with a daemon. ---
	tgtOwner := testdb.MakeUser(t, ctx, fs.pool, "auth-tgt@x.com", "Tgt")
	tgtWS, err := fs.wsS.Create(ctx, tgtOwner, "Auth Tgt", "auth-tgt-ws")
	require.NoError(t, err)
	tgtRuntime := testdb.MakeRuntime(t, ctx, fs.pool, tgtWS.ID, tgtOwner, "auth-tgt-host")

	newProj, err := fs.pm.ForkTemplate(ctx, tplID, tgtWS.ID, tgtOwner, nil)
	require.NoError(t, err)

	// Map cloned agents by handle.
	tgtAgents, err := fs.q.ListAgentsByWorkspace(ctx, tgtWS.ID)
	require.NoError(t, err)
	byHandle := map[string]dbgen.Agent{}
	for _, a := range tgtAgents {
		byHandle[a.Handle] = a
	}

	// === Gap 1: both authoring agents cloned + authorship survives. ===
	clonedWriter, ok := byHandle["writer"]
	require.True(t, ok, "writer must clone (it authored on card A)")
	clonedEditor, ok := byHandle["editor"]
	require.True(t, ok, "editor must clone (it authored on card B) — an authoring agent must survive the freeze even when it isn't the sole mention path")
	require.NotEqual(t, writer.ID, clonedWriter.ID)
	require.NotEqual(t, editor.ID, clonedEditor.ID)

	// Resolve cloned cards by title. (The auto-created "· 总管" main card also
	// forks but is irrelevant here, so filter it out before counting.)
	allClonedCards, err := fs.q.ListTaskCardsForClone(ctx, newProj.ID)
	require.NoError(t, err)
	clonedCards := nonManagerCards(allClonedCards)
	require.Len(t, clonedCards, 2)
	cardByTitle := map[string]dbgen.TaskCard{}
	for _, c := range clonedCards {
		cardByTitle[c.Title] = c
	}
	clonedA, ok := cardByTitle["Card A"]
	require.True(t, ok)
	clonedB, ok := cardByTitle["Card B"]
	require.True(t, ok)

	msgsA, err := fs.q.ListMessagesByCard(ctx, clonedA.ID)
	require.NoError(t, err)
	msgsB, err := fs.q.ListMessagesByCard(ctx, clonedB.ID)
	require.NoError(t, err)

	// Card A: user + 2 agent messages. Card B: user + 1 agent message.
	var agentMsgsA []dbgen.Message
	for _, m := range msgsA {
		if m.Role == "agent" {
			agentMsgsA = append(agentMsgsA, m)
		}
	}
	require.Len(t, agentMsgsA, 2, "card A's two agent messages must both clone")
	for _, am := range agentMsgsA {
		require.NotNil(t, am.AuthorAgentID, "cloned agent message must carry an author")
		require.Equal(t, clonedWriter.ID, *am.AuthorAgentID, "authorship must resolve to the cloned writer via manifest @handle")
	}

	var agentMsgB *dbgen.Message
	for i := range msgsB {
		if msgsB[i].Role == "agent" {
			agentMsgB = &msgsB[i]
		}
	}
	require.NotNil(t, agentMsgB, "card B's agent message must clone")
	require.NotNil(t, agentMsgB.AuthorAgentID)
	require.Equal(t, clonedEditor.ID, *agentMsgB.AuthorAgentID, "card B authorship must resolve to the cloned editor")

	// === Gap 2: the two agent messages on card A share ONE synthetic run. ===
	require.NotNil(t, agentMsgsA[0].TaskRunID)
	require.NotNil(t, agentMsgsA[1].TaskRunID)
	require.Equal(t, *agentMsgsA[0].TaskRunID, *agentMsgsA[1].TaskRunID,
		"both cloned agent messages from one source run-group must point at the SAME synthetic run")
	sharedRun, err := fs.q.GetRun(ctx, *agentMsgsA[0].TaskRunID)
	require.NoError(t, err)
	require.Equal(t, "done", sharedRun.Status, "the shared synthetic run must be terminal")
	require.False(t, sharedRun.SessionID.Valid, "the shared synthetic run must have no session")
	var sharedMeta map[string]any
	require.NoError(t, json.Unmarshal(sharedRun.Metadata, &sharedMeta))
	require.Equal(t, true, sharedMeta["cloned_from_history"])
	require.Equal(t, tgtRuntime, sharedRun.RuntimeID)

	// Card A must have produced exactly ONE run (one RunGroup → one synthetic run).
	runsCardA, err := fs.q.ListRunsByCard(ctx, clonedA.ID)
	require.NoError(t, err)
	require.Len(t, runsCardA, 1, "card A's one source run-group must collapse to one synthetic run")

	// === Gap 3: multi-card ordering, no cross-card mixing. ===
	// Card A's user message content matches A; B's matches B; and within card A
	// the two agent messages preserve their source order (seq 1 before seq 2).
	requireUserText := func(t *testing.T, m dbgen.Message, want string) {
		t.Helper()
		require.Equal(t, "user", m.Role)
		var c map[string]any
		require.NoError(t, json.Unmarshal(m.Content, &c))
		require.Equal(t, want, c["text"])
	}
	requireAgentText := func(t *testing.T, m dbgen.Message, want string) {
		t.Helper()
		require.Equal(t, "agent", m.Role)
		var c map[string]any
		require.NoError(t, json.Unmarshal(m.Content, &c))
		require.Equal(t, want, c["text"])
	}

	// Card A messages come back created_at-ordered: user, then agent seq1, seq2.
	require.Len(t, msgsA, 3, "card A: user + 2 agent messages")
	requireUserText(t, msgsA[0], "alpha @writer")
	requireAgentText(t, msgsA[1], "writer-msg-1")
	requireAgentText(t, msgsA[2], "writer-msg-2")

	// Card B messages: user then agent — and the user content is B's, not A's.
	require.Len(t, msgsB, 2, "card B: user + 1 agent message")
	requireUserText(t, msgsB[0], "bravo @editor")
	requireAgentText(t, msgsB[1], "editor-msg-1")

	// Explicit no-cross-card-mixing: A never contains B's text and vice versa.
	for _, m := range msgsA {
		require.NotContains(t, string(m.Content), "bravo", "card A must not contain card B content")
		require.NotContains(t, string(m.Content), "editor-msg", "card A must not contain card B content")
	}
	for _, m := range msgsB {
		require.NotContains(t, string(m.Content), "alpha", "card B must not contain card A content")
		require.NotContains(t, string(m.Content), "writer-msg", "card B must not contain card A content")
	}
}

// TestForkTemplate_RejectsForeignVersion proves the object-level authz check:
// a caller may fork a public template, but passing a version_id that belongs to
// a DIFFERENT template (e.g. a private one) is rejected — otherwise a caller
// could fork private content by pairing an allowed template id with a foreign
// version id. (Regression test for the final code review's Important finding.)
func TestForkTemplate_RejectsForeignVersion(t *testing.T) {
	ctx := context.Background()
	fs := newForkServices(t)

	owner := testdb.MakeUser(t, ctx, fs.pool, "foreign-ver@x.com", "Owner")
	ws, err := fs.wsS.Create(ctx, owner, "WS", "foreign-ver-ws")
	require.NoError(t, err)

	// Public template A (the one the caller is allowed to fork).
	projA, err := fs.pjS.Create(ctx, owner, ws.ID, "Public A", "public")
	require.NoError(t, err)
	tplAID := fs.makePublicTemplate(t, ctx, projA.ID, owner, "Public Template A")

	// Private template B with its own version — caller is NOT forking B.
	projB, err := fs.pjS.Create(ctx, owner, ws.ID, "Private B", "private")
	require.NoError(t, err)
	tplB, err := fs.pm.PublishTemplate(ctx, projB.ID, owner, "Private Template B", "secret")
	require.NoError(t, err)
	verB, err := fs.pm.PushTemplateVersion(ctx, tplB.ID, owner, "1.0.0")
	require.NoError(t, err)
	// B stays private (no SetVisibility public).

	// Target workspace with a daemon.
	tgtOwner := testdb.MakeUser(t, ctx, fs.pool, "foreign-ver-tgt@x.com", "Tgt")
	tgtWS, err := fs.wsS.Create(ctx, tgtOwner, "Tgt", "foreign-ver-tgt")
	require.NoError(t, err)
	_ = testdb.MakeRuntime(t, ctx, fs.pool, tgtWS.ID, tgtOwner, "tgt-host")

	// Fork public A but hand it B's version id → must be rejected, NOT fork B's content.
	vidB := verB.ID
	_, err = fs.pm.ForkTemplate(ctx, tplAID, tgtWS.ID, tgtOwner, &vidB)
	require.Error(t, err, "forking template A with template B's version id must fail")
}

// TestForkTemplate_StripsSourceProjectIdFromText proves defense layer "A": a
// SOURCE project id written verbatim into a message's free text (content.text)
// must be rewritten to the NEW fork's project id when cloned. The remap helpers
// only touch structured mentions[]/payload fields, so without sanitizeClonedText
// a forked manager agent could scrape the source project's UUID out of cloned
// prose (e.g. a plan that hard-codes "--project <uuid>") and act on it.
func TestForkTemplate_StripsSourceProjectIdFromText(t *testing.T) {
	ctx := context.Background()
	fs := newForkServices(t)

	srcOwner := testdb.MakeUser(t, ctx, fs.pool, "fork-sani-src@x.com", "Src Owner")
	srcWS, err := fs.wsS.Create(ctx, srcOwner, "Src WS", "fork-sani-src-ws")
	require.NoError(t, err)
	srcRuntime := testdb.MakeRuntime(t, ctx, fs.pool, srcWS.ID, srcOwner, "src-host")
	_, err = fs.agS.Create(ctx, srcOwner, service.AgentInput{
		WorkspaceID: srcWS.ID, RuntimeID: srcRuntime, Handle: "writer", Name: "Writer", Instructions: "w",
	})
	require.NoError(t, err)
	srcProj, err := fs.pjS.Create(ctx, srcOwner, srcWS.ID, "Src Project", "src")
	require.NoError(t, err)
	srcCard, err := fs.tkS.Create(ctx, srcOwner, srcProj.ID, "Card", "s", 0)
	require.NoError(t, err)

	// Plant the SOURCE project id into a user message's text (simulating a Jeff
	// plan that hard-codes "--project <src-uuid>").
	planText := "plan: brainrot task create --project " + srcProj.ID.String() + " --title sub"
	_, _, err = fs.msgS.AppendUser(ctx, srcOwner, srcCard.ID, planText, nil)
	require.NoError(t, err)

	tplID := fs.makePublicTemplate(t, ctx, srcProj.ID, srcOwner, "Sani Template")

	tgtOwner := testdb.MakeUser(t, ctx, fs.pool, "fork-sani-tgt@x.com", "Tgt Owner")
	tgtWS, err := fs.wsS.Create(ctx, tgtOwner, "Tgt WS", "fork-sani-tgt-ws")
	require.NoError(t, err)
	_ = testdb.MakeRuntime(t, ctx, fs.pool, tgtWS.ID, tgtOwner, "tgt-host")

	newProj, err := fs.pm.ForkTemplate(ctx, tplID, tgtWS.ID, tgtOwner, nil)
	require.NoError(t, err)

	// Scan every cloned message's content.text across all forked cards — none may
	// still contain the SOURCE project id.
	cards, err := fs.q.ListTaskCardsForClone(ctx, newProj.ID)
	require.NoError(t, err)
	require.NotEmpty(t, cards)
	foundSrc := false
	foundNew := false
	for _, c := range cards {
		msgs, err := fs.q.ListMessagesByCard(ctx, c.ID)
		require.NoError(t, err)
		for _, m := range msgs {
			if strings.Contains(string(m.Content), srcProj.ID.String()) {
				foundSrc = true
			}
			if strings.Contains(string(m.Content), newProj.ID.String()) {
				foundNew = true
			}
		}
	}
	require.False(t, foundSrc, "cloned message text still carries the source project id")
	// The id was rewritten, not deleted: the new project id should appear in the
	// cloned prose where the source id used to be.
	require.True(t, foundNew, "source project id should be rewritten to the new project id")
}
