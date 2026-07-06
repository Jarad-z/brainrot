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
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

// reconcileProjectArtifacts brings the per-project cross-card artifact pool
// in line with `manifest`. Layout:
//
//	<WorkdirRoot>/_projects/<projectID>/artifacts/<cardShort>-<title>/<filename>
//
// where <cardShort> is the first 8 hex chars of the task_card UUID and
// <title> is the card's title sanitized for filesystem use (preserves CJK,
// strips Windows-invalid chars, truncates to 50 chars; falls back to just
// <cardShort> if the sanitized title is empty). <filename> retains any
// workdir-relative subpath the agent wrote (e.g. "src/foo.go" stays).
//
// This pool is a separate tree from the agents' live cwds
// (<WorkdirRoot>/_projects/<projectID>/cards/<cardShort>/ — see prepareWorkdir).
// The pool is a read-only CACHE exposed to the agent via --add-dir so a card
// can see the outputs of every other card in the project (and its own prior
// outputs). The agent's actual outputs are written to its cwd and uploaded by
// scanNewFiles; reconcile never touches the cwd tree.
//
// Active-card protection (the data-loss guard): a card that is CURRENTLY
// running on this daemon (in d.activeCards) is a live working copy. Its pooled
// files may be FRESH outputs the agent just produced but hasn't uploaded yet,
// so the manifest (a server snapshot) won't list them. We therefore SKIP THE
// DELETE/PRUNE pass for active cards — but we do NOT skip the download pass:
// downloads are additive and idempotent, and they are exactly what lets a card
// re-homed to a NEW daemon (no local pooled copy) fetch its own prior outputs.
// Deletes are the only data-loss vector; downloads are always safe.
//
// Note the asymmetry: a sibling card B that just FINISHED on this daemon but
// hasn't uploaded yet is no longer in activeCards, so reconcile WILL prune B's
// not-yet-in-manifest pooled files. That's correct — B's real outputs live in
// B's cwd (cards/<B8>/) and were uploaded by scanNewFiles before B left
// activeCards; the pool is just a cache that re-aligns to server truth.
//
// Concurrency: per-project lock acquired on the artifacts directory using
// the same flock-based helper as the per-card cwd lock. The lock target here
// (the artifacts root) is intentionally DISJOINT from prepareWorkdir's
// per-card lock (cards/<cardShort>/): the lock registry in workdir_{unix,
// windows}.go is a process-global, NON-re-entrant map keyed by path, so these
// two lock sites must never share a path or they would clobber each other's
// registry entry. Two reconciles for the same project on different cards
// serialize on this root lock.
//
// Failures are non-fatal at the call site: the caller logs and continues
// with whatever made it onto disk. Partial state is fine; the next claim
// will retry.
func (d *Daemon) reconcileProjectArtifacts(
	ctx context.Context,
	projectID uuid.UUID,
	manifest []protocol.ArtifactRef,
) (string, error) {
	if projectID == uuid.Nil {
		return "", nil
	}
	artifactsDir := filepath.Join(d.Cfg.WorkdirRoot, "_projects", projectID.String(), "artifacts")
	if err := os.MkdirAll(artifactsDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir project artifacts: %w", err)
	}
	if err := acquireWorkdirLock(artifactsDir); err != nil {
		return "", fmt.Errorf("acquire project artifacts lock: %w", err)
	}
	defer releaseWorkdirLock(artifactsDir)

	// Build the manifest index: cardDirName -> filename -> ref. The two
	// levels mirror the on-disk layout; we walk the disk against this
	// index to decide what to delete vs. download.
	want := make(map[string]map[string]protocol.ArtifactRef)
	for _, ar := range manifest {
		dir := cardDirName(ar.TaskCardID, ar.CardTitle)
		if want[dir] == nil {
			want[dir] = map[string]protocol.ArtifactRef{}
		}
		want[dir][ar.Filename] = ar
	}

	// activePrefixes is the set of <card8> prefixes for cards this daemon is
	// currently running. We match pooled dir names against these to skip the
	// delete pass for live working copies. We match by prefix (not by a
	// manifest-derived dirName→UUID map) on purpose: an active card may have
	// ZERO manifest entries — that is precisely the "fresh outputs not yet
	// uploaded" case D2 must protect — so the manifest cannot be the source of
	// the dir→UUID mapping. Prefix collision (two cards sharing the first 8
	// hex) only ever OVER-protects a cache dir (one skipped prune, self-heals
	// next reconcile); it never causes data loss.
	activePrefixes := map[string]struct{}{}
	d.activeCards.Range(func(k, _ any) bool {
		if id, ok := k.(uuid.UUID); ok {
			activePrefixes[id.String()[:8]] = struct{}{}
		}
		return true
	})
	isActiveDir := func(name string) bool {
		if len(name) < 8 {
			return false
		}
		_, ok := activePrefixes[name[:8]]
		return ok
	}

	// Pass 1: walk every per-card subdirectory and delete files that
	// either (a) aren't in the manifest at all (card excluded the
	// artifact, or the card was deleted) or (b) have a stale sha256
	// (artifact replaced in a later run). Active cards are skipped here
	// (see the active-card protection note above).
	entries, err := os.ReadDir(artifactsDir)
	if err != nil {
		return "", fmt.Errorf("read project artifacts: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if name == ".brainrot_lock" {
			continue
		}
		if !e.IsDir() {
			// Stray file at root — shouldn't happen; remove.
			_ = os.Remove(filepath.Join(artifactsDir, name))
			continue
		}
		// Skip deletes for a card currently running on this daemon: its
		// pooled files may be fresh, not-yet-uploaded outputs. We still let
		// pass 2 download anything missing (so a re-homed card can fetch its
		// own prior outputs), but drop already-current entries from `want`
		// here so pass 2 does not redundantly re-download files we hold.
		if isActiveDir(name) {
			cardWant := want[name]
			for fn := range cardWant {
				abs := filepath.Join(artifactsDir, name, filepath.FromSlash(fn))
				if got := readSidecar(filepath.Dir(abs), filepath.Base(abs)); got != "" {
					if got == cardWant[fn].Sha256 {
						delete(cardWant, fn)
					}
				}
			}
			continue
		}
		cardDir := filepath.Join(artifactsDir, name)
		cardWant := want[name]
		if cardWant == nil {
			// Whole card no longer has any artifacts in the manifest
			// (deleted card, or all its artifacts excluded). Remove
			// the subdirectory recursively.
			_ = os.RemoveAll(cardDir)
			continue
		}
		pruneCardDir(cardDir, cardWant)
		// Drop already-up-to-date entries from `want` so pass 2 doesn't
		// redownload them.
		for fn := range cardWant {
			abs := filepath.Join(cardDir, filepath.FromSlash(fn))
			if got := readSidecar(filepath.Dir(abs), filepath.Base(abs)); got != "" {
				if got == cardWant[fn].Sha256 {
					delete(cardWant, fn)
				}
			}
		}
	}

	// Pass 2: download everything still pending.
	for cardDir, files := range want {
		for fn, ref := range files {
			if err := d.fetchArtifact(ctx, ref, artifactsDir, cardDir, fn); err != nil {
				return artifactsDir, fmt.Errorf("fetch artifact %s/%s: %w", cardDir, fn, err)
			}
		}
	}
	return artifactsDir, nil
}

// pruneCardDir walks one card's subdirectory and deletes files that are
// not present in cardWant (or whose sidecar hash doesn't match).
// cardWant entries are NOT mutated here — the outer pass uses sidecar
// hits to skip already-current entries before download.
func pruneCardDir(cardDir string, cardWant map[string]protocol.ArtifactRef) {
	_ = filepath.Walk(cardDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(cardDir, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(rel, ".sha256") {
			// Drop orphan sidecars whose parent file is gone or not in
			// the manifest — handled by removing the asset above; here
			// just ignore.
			return nil
		}
		ref, ok := cardWant[rel]
		if !ok {
			// File no longer in manifest; remove file + sidecar.
			_ = os.Remove(path)
			_ = os.Remove(path + ".sha256")
			return nil
		}
		// File present in manifest but sidecar mismatch ⇒ stale; remove
		// so pass 2 redownloads.
		got := readSidecar(filepath.Dir(path), filepath.Base(path))
		if got != "" && got != ref.Sha256 {
			_ = os.Remove(path)
			_ = os.Remove(path + ".sha256")
		}
		return nil
	})
	// Best-effort prune of now-empty subdirectories under cardDir
	// (Filename may contain subpaths like "src/foo.go").
	_ = pruneEmptyDirs(cardDir, cardDir)
}

func pruneEmptyDirs(root, dir string) error {
	if dir == root {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return os.Remove(dir)
	}
	return nil
}

func (d *Daemon) fetchArtifact(ctx context.Context, ref protocol.ArtifactRef, artifactsDir, cardDir, relPath string) error {
	rc, err := d.Client.DownloadArtifact(ctx, ref.ID)
	if err != nil {
		return err
	}
	defer rc.Close()

	destDir := filepath.Join(artifactsDir, cardDir, filepath.Dir(filepath.FromSlash(relPath)))
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	dst := filepath.Join(artifactsDir, cardDir, filepath.FromSlash(relPath))

	tmp, err := os.CreateTemp(destDir, ".dl-*")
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
	_ = os.WriteFile(dst+".sha256", []byte(got), 0o644)
	return nil
}

// cardDirName produces a per-card subdirectory name of the form
// "<cardShort>-<title>". cardShort is the leading 8 hex chars of the
// UUID; <title> is sanitized to drop Windows-invalid chars while
// keeping CJK and letters/digits, and truncated to 50 utf-8 chars.
// Empty title (or sanitization to nothing) yields just "<cardShort>".
func cardDirName(cardID uuid.UUID, title string) string {
	short := cardID.String()[:8]
	safe := sanitizeForPath(title, 50)
	if safe == "" {
		return short
	}
	return short + "-" + safe
}

func sanitizeForPath(s string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte('_')
		default:
			if unicode.IsSpace(r) {
				b.WriteByte('_')
			} else if r < 0x20 {
				// strip control chars
				continue
			} else {
				b.WriteRune(r)
			}
		}
		count++
	}
	out := strings.Trim(b.String(), "._-")
	// Defensive: if everything got stripped, return empty so caller falls
	// back to cardShort.
	if !utf8.ValidString(out) {
		return ""
	}
	return out
}
