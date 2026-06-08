//go:build integration

package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/runscope"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// uniqEmail returns a collision-free email for the shared testcontainer DB.
func uniqEmail(prefix string) string {
	return prefix + "-" + strings.ReplaceAll(uuid.NewString(), "-", "") + "@x.com"
}

func TestTask_CreateAndStatus(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	u, _ := authS.Register(ctx, "u@x", "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wt")
	p, _ := pjS.Create(ctx, u.ID, w.ID, "P", "")

	tc, err := tkS.Create(ctx, u.ID, p.ID, "T1", "", 0)
	require.NoError(t, err)
	require.Equal(t, "open", tc.Status)

	require.NoError(t, tkS.SetStatus(ctx, u.ID, tc.ID, "done"))

	rows, err := tkS.List(ctx, u.ID, p.ID)
	require.NoError(t, err)
	// Project.Create auto-provisions a kind='main' card (the "· 总管" card holding
	// built-in Jeff). Filter it out so we assert on the card this test created.
	var normal []dbgen.ListTaskCardsByProjectRow
	for _, r := range rows {
		if r.Kind == "normal" {
			normal = append(normal, r)
		}
	}
	require.Len(t, normal, 1)
	require.Equal(t, "done", normal[0].Status)
	require.False(t, normal[0].Busy)
}

func TestTask_ViewerCannotCreate(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@y", "O", "pwpw1234")
	viewer, _ := authS.Register(ctx, "v@y", "V", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wt2")
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")

	_, err := tkS.Create(ctx, viewer.ID, p.ID, "T", "", 0)
	require.ErrorIs(t, err, service.ErrForbidden)
}

func TestTask_UpdateMeta(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	bus := events.NewBus()
	tkS := service.NewTask(pool, q, wsS, pjS).WithBus(bus)
	ctx := context.Background()

	stop := make(chan struct{})
	defer close(stop)
	sub := bus.Subscribe(stop)
	// Drain any TaskCreated events from the Create() calls below so the
	// later assertion sees only TaskUpdated.
	drain := func() {
		for {
			select {
			case <-sub:
			case <-time.After(50 * time.Millisecond):
				return
			}
		}
	}

	owner, _ := authS.Register(ctx, "o@um", "O", "pwpw1234")
	viewer, _ := authS.Register(ctx, "v@um", "V", "pwpw1234")
	stranger, _ := authS.Register(ctx, "s@um", "S", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wt-um")
	require.NoError(t, wsS.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	tc, err := tkS.Create(ctx, owner.ID, p.ID, "Original title", "Original summary", 0)
	require.NoError(t, err)
	drain()

	strp := func(s string) *string { return &s }

	// Title-only patch publishes TaskUpdated on the project scope.
	require.NoError(t, tkS.UpdateMeta(ctx, owner.ID, tc.ID, strp("New title"), nil))
	select {
	case ev := <-sub:
		require.Equal(t, events.TaskUpdated, ev.Type)
		require.Equal(t, "project", ev.Scope)
		require.Equal(t, p.ID, ev.ID)
		task, ok := ev.Payload["task"].(dbgen.TaskCard)
		require.True(t, ok, "payload must carry the updated TaskCard")
		require.Equal(t, "New title", task.Title)
		require.Equal(t, "Original summary", task.Summary, "untouched field present in event payload")
	case <-time.After(time.Second):
		t.Fatal("expected TaskUpdated event was not published")
	}

	got, err := tkS.Get(ctx, owner.ID, tc.ID)
	require.NoError(t, err)
	require.Equal(t, "New title", got.Title)
	require.Equal(t, "Original summary", got.Summary, "summary must be left alone when not patched")

	// Summary-only patch.
	require.NoError(t, tkS.UpdateMeta(ctx, owner.ID, tc.ID, nil, strp("New summary")))
	drain()
	got, err = tkS.Get(ctx, owner.ID, tc.ID)
	require.NoError(t, err)
	require.Equal(t, "New title", got.Title)
	require.Equal(t, "New summary", got.Summary)

	// Both at once.
	require.NoError(t, tkS.UpdateMeta(ctx, owner.ID, tc.ID, strp("Both T"), strp("Both S")))
	drain()
	got, err = tkS.Get(ctx, owner.ID, tc.ID)
	require.NoError(t, err)
	require.Equal(t, "Both T", got.Title)
	require.Equal(t, "Both S", got.Summary)

	// Nothing to update → invalid arg.
	require.ErrorIs(t, tkS.UpdateMeta(ctx, owner.ID, tc.ID, nil, nil), service.ErrInvalidArg)

	// Empty title (whitespace) → invalid arg.
	require.ErrorIs(t, tkS.UpdateMeta(ctx, owner.ID, tc.ID, strp("   "), nil), service.ErrInvalidArg)

	// Viewer cannot patch.
	require.ErrorIs(t, tkS.UpdateMeta(ctx, viewer.ID, tc.ID, strp("X"), nil), service.ErrForbidden)

	// Stranger (not in workspace) also forbidden — different code path
	// from viewer; goes through requireRole's "no role" branch.
	require.ErrorIs(t, tkS.UpdateMeta(ctx, stranger.ID, tc.ID, strp("X"), nil), service.ErrForbidden)
}

// TestTaskCreate_RunScopedToOtherProject_Rejected proves a per-run agent PAT
// confined to project pA cannot create a card in a DIFFERENT project pB, even
// though the caller has owner RBAC on pB's workspace. Maps to HTTP 403.
func TestTaskCreate_RunScopedToOtherProject_Rejected(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	u, _ := authS.Register(ctx, uniqEmail("scope-other"), "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wt-scope-other")
	pA, _ := pjS.Create(ctx, u.ID, w.ID, "PA", "")
	pB, _ := pjS.Create(ctx, u.ID, w.ID, "PB", "")

	scoped := runscope.WithProject(ctx, pA.ID)
	_, err := tkS.Create(scoped, u.ID, pB.ID, "t", "s", 0)
	require.ErrorIs(t, err, service.ErrProjectScopeViolation)
}

// TestTaskCreate_RunScopedToSameProject_Allowed proves the guard does NOT fire
// when a per-run agent acts within its own project.
func TestTaskCreate_RunScopedToSameProject_Allowed(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	u, _ := authS.Register(ctx, uniqEmail("scope-same"), "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wt-scope-same")
	pA, _ := pjS.Create(ctx, u.ID, w.ID, "PA", "")

	scoped := runscope.WithProject(ctx, pA.ID)
	_, err := tkS.Create(scoped, u.ID, pA.ID, "t", "s", 0)
	require.NoError(t, err)
}

// TestTaskCreate_NoRunScope_Allowed proves a human session / unscoped PAT
// (runscope.Project returns ok==false) behaves exactly as before — no check.
func TestTaskCreate_NoRunScope_Allowed(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	ctx := context.Background()

	u, _ := authS.Register(ctx, uniqEmail("scope-none"), "U", "pwpw1234")
	w, _ := wsS.Create(ctx, u.ID, "W", "wt-scope-none")
	pB, _ := pjS.Create(ctx, u.ID, w.ID, "PB", "")

	// plain ctx — no runscope → human/unscoped, must succeed.
	_, err := tkS.Create(ctx, u.ID, pB.ID, "t", "s", 0)
	require.NoError(t, err)
}
