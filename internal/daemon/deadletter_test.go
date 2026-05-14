package daemon

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

func TestDeadLetter_WriteAndReplay(t *testing.T) {
	dir := t.TempDir()
	dl := NewDeadLetter(filepath.Join(dir, "dl"))

	runID := uuid.New()
	require.NoError(t, dl.Write(runID, protocol.MessageReport{Seq: 1, Role: "agent", Content: map[string]any{"x": 1}}))
	require.NoError(t, dl.Write(runID, protocol.MessageReport{Seq: 2, Role: "agent", Content: map[string]any{"x": 2}}))

	var mu sync.Mutex
	var got []int
	ok := func(ctx context.Context, rid uuid.UUID, mr protocol.MessageReport) error {
		mu.Lock()
		got = append(got, mr.Seq)
		mu.Unlock()
		return nil
	}
	require.NoError(t, dl.Replay(context.Background(), ok))
	require.Equal(t, []int{1, 2}, got)

	files, _ := dl.ListAll()
	require.Len(t, files, 0)
}

func TestDeadLetter_ReplayFailureDeletesAnyway(t *testing.T) {
	dir := t.TempDir()
	dl := NewDeadLetter(filepath.Join(dir, "dl"))

	runID := uuid.New()
	require.NoError(t, dl.Write(runID, protocol.MessageReport{Seq: 1, Role: "agent", Content: map[string]any{}}))

	fail := func(ctx context.Context, rid uuid.UUID, mr protocol.MessageReport) error {
		return errors.New("server permanently rejected")
	}
	require.NoError(t, dl.Replay(context.Background(), fail))
	files, _ := dl.ListAll()
	require.Len(t, files, 0)
}
