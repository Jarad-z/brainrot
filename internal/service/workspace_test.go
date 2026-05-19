//go:build integration

package service_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestWorkspace_CreateMakesOwnerMember(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	u, err := auth.Register(ctx, "owner@example.com", "Owner", "pw1234567")
	require.NoError(t, err)
	w, err := ws.Create(ctx, u.ID, "Acme", "acme")
	require.NoError(t, err)

	role, err := ws.RoleFor(ctx, w.ID, u.ID)
	require.NoError(t, err)
	require.Equal(t, service.RoleOwner, role)
}

func TestWorkspace_RBAC_NonOwnerCannotPromote(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "o@example.com", "O", "pw1234567")
	viewer, _ := auth.Register(ctx, "v@example.com", "V", "pw1234567")
	w, _ := ws.Create(ctx, owner.ID, "Acme", "acme2")

	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))

	// Owner can promote viewer to editor
	require.NoError(t, ws.UpdateMemberRole(ctx, w.ID, viewer.ID, owner.ID, service.RoleEditor))

	// Non-member (third party) cannot perform any role change
	thirdParty, _ := auth.Register(ctx, "t@example.com", "T", "pw1234567")
	err := ws.UpdateMemberRole(ctx, w.ID, owner.ID, thirdParty.ID, service.RoleViewer)
	require.ErrorIs(t, err, service.ErrForbidden)
}

func TestWorkspace_ListForUser(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	u, _ := auth.Register(ctx, "u@example.com", "U", "pw1234567")
	_, err := ws.Create(ctx, u.ID, "First", "first")
	require.NoError(t, err)
	_, err = ws.Create(ctx, u.ID, "Second", "second")
	require.NoError(t, err)

	list, err := ws.ListForUser(ctx, u.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
}

func TestWorkspace_ListMembers(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "lm-o@x", "O", "pwpw1234")
	editor, _ := auth.Register(ctx, "lm-e@x", "E", "pwpw1234")
	outsider, _ := auth.Register(ctx, "lm-out@x", "X", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "lm")
	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	members, err := ws.ListMembers(ctx, w.ID, owner.ID)
	require.NoError(t, err)
	require.Len(t, members, 2)

	_, err = ws.ListMembers(ctx, w.ID, outsider.ID)
	require.ErrorIs(t, err, service.ErrForbidden)
}

func TestWorkspace_InviteByEmail_ExistingUserAddedAsMember(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "inv-o@x", "O", "pwpw1234")
	target, _ := auth.Register(ctx, "inv-t@x", "T", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "inv")

	require.NoError(t, ws.InviteByEmail(ctx, w.ID, owner.ID, "inv-t@x", service.RoleEditor))

	role, err := ws.RoleFor(ctx, w.ID, target.ID)
	require.NoError(t, err)
	require.Equal(t, service.RoleEditor, role)
}

func TestWorkspace_InviteByEmail_UnknownEmailReturnsNotFound(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "inv-o2@x", "O", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "inv2")

	err := ws.InviteByEmail(ctx, w.ID, owner.ID, "ghost@nowhere", service.RoleEditor)
	require.ErrorIs(t, err, service.ErrUserNotFound)
}

func TestWorkspace_InviteByEmail_NonOwnerForbidden(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "inv-o3@x", "O", "pwpw1234")
	editor, _ := auth.Register(ctx, "inv-e3@x", "E", "pwpw1234")
	_, _ = auth.Register(ctx, "inv-t3@x", "T", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "W", "inv3")
	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	err := ws.InviteByEmail(ctx, w.ID, editor.ID, "inv-t3@x", service.RoleEditor)
	require.ErrorIs(t, err, service.ErrForbidden)
}

func TestWorkspace_Update_NameAndSlug(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, _ := auth.Register(ctx, "up-o@x", "O", "pwpw1234")
	editor, _ := auth.Register(ctx, "up-e@x", "E", "pwpw1234")
	w, _ := ws.Create(ctx, owner.ID, "Old", "old-slug")
	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	newName := "Renamed"
	updated, err := ws.Update(ctx, w.ID, owner.ID, &newName, nil)
	require.NoError(t, err)
	require.Equal(t, "Renamed", updated.Name)
	require.Equal(t, "old-slug", updated.Slug)

	_, err = ws.Update(ctx, w.ID, editor.ID, &newName, nil)
	require.ErrorIs(t, err, service.ErrForbidden)
}

func TestWorkspace_LeaveWorkspace_EditorLeaves(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, err := auth.Register(ctx, "leave-o@x", "O", "pwpw1234")
	require.NoError(t, err)
	editor, err := auth.Register(ctx, "leave-e@x", "E", "pwpw1234")
	require.NoError(t, err)
	w, err := ws.Create(ctx, owner.ID, "W", "leave-editor")
	require.NoError(t, err)
	require.NoError(t, ws.AddMember(ctx, w.ID, owner.ID, editor.ID, service.RoleEditor))

	require.NoError(t, ws.LeaveWorkspace(ctx, w.ID, editor.ID))

	_, err = ws.RoleFor(ctx, w.ID, editor.ID)
	require.ErrorIs(t, err, service.ErrNotMember)
}

func TestWorkspace_LeaveWorkspace_LastOwnerBlocked(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, err := auth.Register(ctx, "leave-solo@x", "O", "pwpw1234")
	require.NoError(t, err)
	w, err := ws.Create(ctx, owner.ID, "W", "leave-last-owner")
	require.NoError(t, err)

	err = ws.LeaveWorkspace(ctx, w.ID, owner.ID)
	require.ErrorIs(t, err, service.ErrLastOwner)
}

func TestWorkspace_LeaveWorkspace_NonMemberForbidden(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner, err := auth.Register(ctx, "leave-o2@x", "O", "pwpw1234")
	require.NoError(t, err)
	outsider, err := auth.Register(ctx, "leave-out@x", "X", "pwpw1234")
	require.NoError(t, err)
	w, err := ws.Create(ctx, owner.ID, "W", "leave-non-member")
	require.NoError(t, err)

	err = ws.LeaveWorkspace(ctx, w.ID, outsider.ID)
	require.ErrorIs(t, err, service.ErrForbidden)
}

func TestWorkspace_LeaveWorkspace_OwnerLeavesWhenOtherOwnerRemains(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	auth := service.NewAuth(pool, q)
	ws := service.NewWorkspace(pool, q)
	ctx := context.Background()

	owner1, err := auth.Register(ctx, "leave-2o-a@x", "A", "pwpw1234")
	require.NoError(t, err)
	owner2, err := auth.Register(ctx, "leave-2o-b@x", "B", "pwpw1234")
	require.NoError(t, err)
	w, err := ws.Create(ctx, owner1.ID, "W", "leave-2-owners")
	require.NoError(t, err)
	require.NoError(t, ws.AddMember(ctx, w.ID, owner1.ID, owner2.ID, service.RoleOwner))

	require.NoError(t, ws.LeaveWorkspace(ctx, w.ID, owner1.ID))

	_, err = ws.RoleFor(ctx, w.ID, owner1.ID)
	require.ErrorIs(t, err, service.ErrNotMember)

	role, err := ws.RoleFor(ctx, w.ID, owner2.ID)
	require.NoError(t, err)
	require.Equal(t, service.RoleOwner, role)
}
