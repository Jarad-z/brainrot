package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

// reconcilePluginAttachments fetches each attached plugin's zip into the
// daemon-level cache, verifies sha256 against what the server claims, and
// returns the backend-side attachment list with CachedZipPath populated.
//
// Cache layout: <WorkdirRoot>/_plugins/<version_id>.zip
//   - Keyed by version_id (content-addressed via sha256 sidecar check).
//   - Shared across all (card, agent) workdirs on this daemon — multiple
//     tasks pulling the same version pay one network round-trip.
//   - Stale entries: not GCed in v1 (LRU is a follow-up). Negligible storage
//     pressure in practice (a plugin zip is ≤ 2 MB; thousands of plugins
//     would be ≤ a few GB).
//
// Per-attachment failures are LOGGED, not fatal. The returned slice keeps
// the entry with CachedZipPath="" so the backend can decide to skip vs
// hard-fail. v1 chooses to skip (the agent still runs, just without that
// plugin overlaid). The server-side dispatcher already filtered out plugins
// with no resolved VersionID, so we should rarely see this path.
func (d *Daemon) reconcilePluginAttachments(
	ctx context.Context,
	in []protocol.PluginAttachment,
) []backend.PluginAttachment {
	if len(in) == 0 {
		return nil
	}
	cacheDir := filepath.Join(d.Cfg.WorkdirRoot, "_plugins")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		log.Printf("plugins: mkdir cache %s: %v", cacheDir, err)
		return nil
	}

	out := make([]backend.PluginAttachment, 0, len(in))
	for _, p := range in {
		entry := backend.PluginAttachment{
			PluginID:       p.PluginID.String(),
			VersionID:      p.VersionID.String(),
			PluginName:     p.PluginName,
			Version:        p.Version,
			Manifest:       p.Manifest,
			ChecksumSHA256: p.ChecksumSHA256,
		}
		zipPath := filepath.Join(cacheDir, p.VersionID.String()+".zip")

		// Cache hit + checksum matches → reuse.
		if existing, err := readSha256OfFile(zipPath); err == nil && existing == p.ChecksumSHA256 {
			entry.CachedZipPath = zipPath
			out = append(out, entry)
			continue
		}

		// Either missing or stale (checksum mismatch). Re-fetch atomically.
		path, err := d.fetchPluginVersionToCache(ctx, p.VersionID, p.ChecksumSHA256, zipPath)
		if err != nil {
			log.Printf("plugins: fetch %s (%s@%s): %v", p.PluginName, p.Version, p.VersionID, err)
			out = append(out, entry) // CachedZipPath remains ""
			continue
		}
		entry.CachedZipPath = path
		out = append(out, entry)
	}
	return out
}

func (d *Daemon) fetchPluginVersionToCache(ctx context.Context, verID uuid.UUID, want, dst string) (string, error) {
	rc, err := d.Client.DownloadPluginVersion(ctx, verID)
	if err != nil {
		return "", err
	}
	defer rc.Close()

	tmp := dst + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	hasher := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, hasher), rc)
	closeErr := f.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return "", closeErr
	}
	got := hex.EncodeToString(hasher.Sum(nil))
	// Defense in depth: we always require a non-empty want. The server's
	// plugin_version.checksum_sha256 column is NOT NULL so an empty want
	// would only occur from a corrupted protocol path — and that is exactly
	// the case where we want to fail loudly rather than skip verification.
	if want == "" || got != want {
		_ = os.Remove(tmp)
		return "", errors.New("plugin zip sha256 mismatch (corrupt blob, tampered upstream, or missing expected checksum)")
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	return dst, nil
}

func readSha256OfFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
