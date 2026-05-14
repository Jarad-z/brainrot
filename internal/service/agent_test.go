//go:build integration

package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestAgent_CreateRejectsDangerousArgs(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@a", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "wa")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")

	_, err := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "scripter", Name: "S",
		CustomArgs: []string{"--dangerously-skip-permissions"},
	})
	require.ErrorContains(t, err, "danger")
}

func TestAgent_HandleUniquePerWorkspace(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@b", "O", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "wb")
	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")

	_, err := agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W",
	})
	require.NoError(t, err)
	_, err = agSvc.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W2",
	})
	require.ErrorContains(t, err, "already taken")
}

func TestAgent_ViewerCannotCreate(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authSvc := service.NewAuth(pool, q)
	wsSvc := service.NewWorkspace(pool, q)
	rtSvc := service.NewRuntime(pool, q)
	agSvc := service.NewAgent(pool, q, wsSvc)
	ctx := context.Background()

	owner, _ := authSvc.Register(ctx, "o@v", "O", "pwpw1234")
	viewer, _ := authSvc.Register(ctx, "v@v", "V", "pwpw1234")
	w, _ := wsSvc.Create(ctx, owner.ID, "W", "wv")
	require.NoError(t, wsSvc.AddMember(ctx, w.ID, owner.ID, viewer.ID, service.RoleViewer))

	tok, _, _ := rtSvc.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtSvc.Register(ctx, tok, "h", "linux", "amd64", "M")

	_, err := agSvc.Create(ctx, viewer.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "writer", Name: "W",
	})
	require.ErrorIs(t, err, service.ErrForbidden)
}
