package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

// reconcileProjectAssets brings the daemon-local per-project asset cache in
// line with `manifest`. Returns the absolute path to the assets directory on
// success; the caller passes this path to the agent backend so the CLI can be
// granted access via --add-dir.
//
// Layout: <WorkdirRoot>/_projects/<projectID>/assets/<filename>, with a
// sidecar <filename>.sha256 storing the expected hex digest so subsequent
// reconciles can detect drift without rehashing every file. This dir lives
// alongside the card cwds under _projects/<projectID>/; workdir_gc.go's
// gcCardCwds only reclaims _projects/<pid>/cards/* and never touches the
// assets/ or artifacts/ sibling pools.
//
// Concurrency: same project can be touched by multiple runs in parallel
// (different cards / agents on the same daemon). We hold the per-project
// workdir lock for the duration of the reconcile so two reconcile passes
// don't fight over the same filenames.
//
// On any download failure we leave the cache in a partial state and return
// (the assets dir is still usable, just incomplete). The caller logs and
// continues so the agent at least gets the files we already had.
func (d *Daemon) reconcileProjectAssets(
	ctx context.Context,
	projectID uuid.UUID,
	manifest []protocol.AssetRef,
) (string, error) {
	if projectID == uuid.Nil {
		return "", nil
	}
	assetsDir := filepath.Join(d.Cfg.WorkdirRoot, "_projects", projectID.String(), "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir project assets: %w", err)
	}

	// Acquire the per-project lock. Reuses the workdir lock helper because
	// the locking primitive is the same — flock on a sentinel file inside
	// the directory.
	if err := acquireWorkdirLock(assetsDir); err != nil {
		return "", fmt.Errorf("acquire project assets lock: %w", err)
	}
	defer releaseWorkdirLock(assetsDir)

	// Index manifest by filename for O(1) lookup. Filenames are scoped to a
	// single project so we don't expect collisions; if one happens we keep
	// the last entry (manifest order is server-side stable: created_at DESC).
	want := make(map[string]protocol.AssetRef, len(manifest))
	for _, a := range manifest {
		want[a.Filename] = a
	}

	// Pass 1: delete local entries that aren't in the manifest, or whose
	// sidecar hash doesn't match (corrupted or replaced upstream).
	entries, err := os.ReadDir(assetsDir)
	if err != nil {
		return "", fmt.Errorf("read project assets: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		// Skip the lock sentinel and sidecars; sidecars are pruned alongside
		// their parent file below.
		if name == ".brainrot_lock" || strings.HasSuffix(name, ".sha256") {
			continue
		}
		ref, ok := want[name]
		if !ok {
			removeAssetWithSidecar(assetsDir, name)
			continue
		}
		// Cheap hash check via sidecar — avoids rehashing the file content.
		got := readSidecar(assetsDir, name)
		if got != "" && got == ref.Sha256 {
			delete(want, name) // already up-to-date
		} else {
			removeAssetWithSidecar(assetsDir, name)
		}
	}

	// Pass 2: download anything still in `want` (= missing locally or stale).
	for _, ref := range want {
		if err := d.fetchAsset(ctx, projectID, ref, assetsDir); err != nil {
			return assetsDir, fmt.Errorf("fetch asset %s: %w", ref.Filename, err)
		}
	}
	return assetsDir, nil
}

func (d *Daemon) fetchAsset(ctx context.Context, projectID uuid.UUID, ref protocol.AssetRef, dir string) error {
	rc, err := d.Client.DownloadAsset(ctx, projectID, ref.ID)
	if err != nil {
		return err
	}
	defer rc.Close()

	// Write to a temp file in the same directory, then atomic-rename. This
	// avoids partial files being observable to a parallel agent process that
	// might be in the middle of reading the directory.
	dst := filepath.Join(dir, ref.Filename)
	tmp, err := os.CreateTemp(dir, ".dl-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), rc); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if ref.Sha256 != "" && got != ref.Sha256 {
		_ = os.Remove(tmpName)
		return fmt.Errorf("sha256 mismatch (manifest=%s, got=%s)", ref.Sha256, got)
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	// Write sidecar; failure here is non-fatal (next reconcile will rehash
	// and notice the missing sidecar, then redownload — wasteful but safe).
	_ = os.WriteFile(dst+".sha256", []byte(got), 0o644)
	return nil
}

func readSidecar(dir, name string) string {
	b, err := os.ReadFile(filepath.Join(dir, name+".sha256"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func removeAssetWithSidecar(dir, name string) {
	_ = os.Remove(filepath.Join(dir, name))
	_ = os.Remove(filepath.Join(dir, name+".sha256"))
}
