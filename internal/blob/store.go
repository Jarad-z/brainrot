package blob

import (
	"context"
	"io"
)

// BlobStore is a content-addressable file store abstraction. The key
// returned by Put is opaque and must be passed back to Get/Delete; impls
// are free to encode whatever they need (uuid, sha256, content addr, etc.).
//
// Get returns an io.ReadSeekCloser (not a bare io.ReadCloser) so handlers can
// hand the blob straight to http.ServeContent for Range / conditional-request
// support (gap-31). This is a covariant tightening: every existing io.Copy
// caller keeps working unchanged. The localfs impl already returns *os.File,
// which satisfies it for free.
type BlobStore interface {
	Put(ctx context.Context, filename, mimeType string, src io.Reader) (key string, err error)
	Get(ctx context.Context, key string) (io.ReadSeekCloser, error)
	Delete(ctx context.Context, key string) error
}
