//go:build integration || e2e

package testdb

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	_ "github.com/golang-migrate/migrate/v4/source/file"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// Start launches a fresh Postgres 17 container, applies all migrations,
// and returns a connected pool. The container is torn down when t completes.
func Start(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	pgC, err := postgres.Run(ctx,
		"postgres:17",
		postgres.WithDatabase("brainrot_test"),
		postgres.WithUsername("brainrot"),
		postgres.WithPassword("brainrot_test"),
		postgres.BasicWaitStrategies(),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = pgC.Terminate(ctx) })

	connStr, err := pgC.ConnectionString(ctx, "sslmode=disable")
	require.NoError(t, err)

	migrationsURL := migrationsFileURL(findMigrationsDir(t))
	m, err := migrate.New(migrationsURL, connStr)
	require.NoError(t, err)
	require.NoError(t, m.Up())

	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// migrationsFileURL converts an OS path to a file URL the
// golang-migrate file source can parse on both POSIX and Windows.
// On Windows we use the opaque form (file:D:/repo/migrations) so the
// drive letter survives net/url parsing — file:// variants either lose
// the drive letter (file:///D:/...) or treat it as a host (file://D:/...).
func migrationsFileURL(path string) string {
	slashed := filepath.ToSlash(path)
	if strings.HasPrefix(slashed, "/") {
		// POSIX absolute path
		return "file://" + slashed
	}
	// Windows absolute path with drive letter (e.g. D:/repo/migrations)
	return "file:" + slashed
}

func findMigrationsDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	for {
		candidate := filepath.Join(wd, "migrations")
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			t.Fatalf("could not find migrations dir starting from %s", wd)
		}
		wd = parent
	}
}

// MakeUser inserts a minimal app_user and returns its id. The password_hash
// is a fixed placeholder; do not use this in tests that exercise auth flows.
func MakeUser(t *testing.T, ctx context.Context, pool *pgxpool.Pool, email, name string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(ctx,
		`INSERT INTO app_user (email, name, password_hash) VALUES ($1, $2, 'x') RETURNING id`,
		email, name,
	).Scan(&id)
	require.NoError(t, err)
	return id
}

// MakeRuntime registers a minimal active runtime for (wsID, userID) so that
// agent rows have a runtime to attach to. Placeholder host/os/arch/secret_hash
// are used; do not use in tests that exercise daemon registration flow.
func MakeRuntime(t *testing.T, ctx context.Context, pool *pgxpool.Pool, wsID, userID uuid.UUID, name string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := pool.QueryRow(ctx, `
		INSERT INTO agent_runtime (workspace_id, user_id, name, host, os, arch, secret_hash, capacity)
		VALUES ($1, $2, $3, 'test-host', 'linux', 'amd64', 'x', 8)
		RETURNING id`,
		wsID, userID, name,
	).Scan(&id)
	require.NoError(t, err)
	return id
}
