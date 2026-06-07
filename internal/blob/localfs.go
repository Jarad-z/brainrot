package blob

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

type LocalFS struct{ root string }

func NewLocalFS(root string) (*LocalFS, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	return &LocalFS{root: root}, nil
}

// Put writes src to <root>/<2-char-prefix>/<uuid>. The 2-char prefix
// keeps any single directory bounded (~256 buckets) since most file
// systems get slow with hundreds of thousands of entries per dir.
func (l *LocalFS) Put(ctx context.Context, filename, mimeType string, src io.Reader) (string, error) {
	id := uuid.NewString()
	dir := filepath.Join(l.root, id[:2])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, id)
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(f, src); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return id, nil
}

func (l *LocalFS) pathFor(key string) string {
	return filepath.Join(l.root, key[:2], key)
}

func (l *LocalFS) Get(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	f, err := os.Open(l.pathFor(key))
	if err != nil {
		return nil, fmt.Errorf("blob.Get: %w", err)
	}
	return f, nil // *os.File implements io.ReadSeekCloser
}

func (l *LocalFS) Delete(ctx context.Context, key string) error {
	return os.Remove(l.pathFor(key))
}
