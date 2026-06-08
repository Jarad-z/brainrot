package runscope

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestProject_PresentAndAbsent(t *testing.T) {
	// absent
	_, ok := Project(context.Background())
	require.False(t, ok)

	// present
	pid := uuid.New()
	got, ok := Project(WithProject(context.Background(), pid))
	require.True(t, ok)
	require.Equal(t, pid, got)
}
