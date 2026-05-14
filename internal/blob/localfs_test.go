package blob_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/blob"
)

func TestLocalFS_PutGetRoundTrip(t *testing.T) {
	dir := t.TempDir()
	store, err := blob.NewLocalFS(dir)
	require.NoError(t, err)

	key, err := store.Put(context.Background(), "hello.txt", "text/plain", bytes.NewReader([]byte("hi")))
	require.NoError(t, err)
	require.NotEmpty(t, key)

	rc, err := store.Get(context.Background(), key)
	require.NoError(t, err)
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	require.Equal(t, "hi", string(b))
}

func TestLocalFS_DeleteRemoves(t *testing.T) {
	dir := t.TempDir()
	store, _ := blob.NewLocalFS(dir)
	key, _ := store.Put(context.Background(), "a", "text/plain", bytes.NewReader([]byte("x")))
	require.NoError(t, store.Delete(context.Background(), key))
	_, err := store.Get(context.Background(), key)
	require.Error(t, err)
}
