//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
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
