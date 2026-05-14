package blob

import (
	"context"
	"io"
)

// BlobStore is a content-addressable file store abstraction. The key
// returned by Put is opaque and must be passed back to Get/Delete; impls
// are free to encode whatever they need (uuid, sha256, content addr, etc.).
type BlobStore interface {
	Put(ctx context.Context, filename, mimeType string, src io.Reader) (key string, err error)
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Delete(ctx context.Context, key string) error
}
