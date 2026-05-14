//go:build integration

package testdb_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/testdb"
)

func TestStart_AppliesMigrations(t *testing.T) {
	pool := testdb.Start(t)
	var n int
	require.NoError(t, pool.QueryRow(context.Background(),
		`SELECT count(*) FROM information_schema.tables WHERE table_schema='public'`).Scan(&n))
	require.GreaterOrEqual(t, n, 4)
}
