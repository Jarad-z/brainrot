package daemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

// writePooledArtifact drops a file + its sidecar into the artifacts pool the
// way fetchArtifact would, so reconcile sees an existing on-disk artifact.
func writePooledArtifact(t *testing.T, artifactsDir, cardDir, rel, content, sha string) {
	t.Helper()
	dst := filepath.Join(artifactsDir, cardDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst+".sha256", []byte(sha), 0o644); err != nil {
		t.Fatal(err)
	}
}

func artifactsRoot(root string, projectID uuid.UUID) string {
	return filepath.Join(root, "_projects", projectID.String(), "artifacts")
}

// TestReconcile_PrunesNonManifestFilesForInactiveCard is the baseline: a card
// that is NOT currently running on this daemon is a pure cache. Files on disk
// that are absent from the manifest get pruned (aligned to server truth).
func TestReconcile_PrunesNonManifestFilesForInactiveCard(t *testing.T) {
	d, root := newTestDaemon(t)
	projectID := uuid.New()
	cardID := uuid.New()
	artDir := artifactsRoot(root, projectID)
	dir := cardDirName(cardID, "siblingcard")

	// Stale local file, not in the (empty) manifest.
	writePooledArtifact(t, artDir, dir, "old.txt", "old", "deadbeef")

	// Empty manifest = "this project's pool should have nothing".
	if _, err := d.reconcileProjectArtifacts(context.Background(), projectID, nil); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if _, err := os.Stat(filepath.Join(artDir, dir, "old.txt")); !os.IsNotExist(err) {
		t.Errorf("inactive card's non-manifest file should be pruned, but it survived: %v", err)
	}
}

// TestReconcile_SkipsDeletesForActiveCard is the core D2 behavior. A card that
// IS currently running on this daemon (in activeCards) must NOT have its pooled
// files pruned, even if they are absent from the manifest — those files may be
// freshly produced by the live agent and not yet uploaded to the server.
func TestReconcile_SkipsDeletesForActiveCard(t *testing.T) {
	d, root := newTestDaemon(t)
	projectID := uuid.New()
	cardID := uuid.New()
	artDir := artifactsRoot(root, projectID)
	dir := cardDirName(cardID, "mycard")

	writePooledArtifact(t, artDir, dir, "fresh.txt", "fresh", "deadbeef")

	// Mark the card active — simulating handleTask having Stored it.
	d.activeCards.Store(cardID, struct{}{})

	if _, err := d.reconcileProjectArtifacts(context.Background(), projectID, nil); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if _, err := os.Stat(filepath.Join(artDir, dir, "fresh.txt")); err != nil {
		t.Errorf("active card's file must NOT be pruned, but it was deleted: %v", err)
	}
}

// TestReconcile_DoesNotRemoveAllActiveCardDir guards the whole-directory
// RemoveAll path (artifacts.go pass1 "card not in manifest"). If a card is
// active but has zero manifest entries (e.g. its artifacts were just produced
// and not uploaded), the ENTIRE card dir must survive — not be RemoveAll'd.
func TestReconcile_DoesNotRemoveAllActiveCardDir(t *testing.T) {
	d, root := newTestDaemon(t)
	projectID := uuid.New()
	cardID := uuid.New()
	artDir := artifactsRoot(root, projectID)
	dir := cardDirName(cardID, "livecard")

	writePooledArtifact(t, artDir, dir, "nested/a.bin", "x", "deadbeef")
	d.activeCards.Store(cardID, struct{}{})

	// Manifest is empty → without the active guard, pass1 would RemoveAll dir.
	if _, err := d.reconcileProjectArtifacts(context.Background(), projectID, nil); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if _, err := os.Stat(filepath.Join(artDir, dir, "nested", "a.bin")); err != nil {
		t.Errorf("active card's whole dir must survive an empty manifest: %v", err)
	}
}

// TestReconcile_RemovesAllInactiveCardNotInManifest confirms the inverse:
// an INACTIVE card with no manifest entries IS removed wholesale (deleted card
// or fully-excluded card → its cache dir should go).
func TestReconcile_RemovesAllInactiveCardNotInManifest(t *testing.T) {
	d, root := newTestDaemon(t)
	projectID := uuid.New()
	cardID := uuid.New()
	artDir := artifactsRoot(root, projectID)
	dir := cardDirName(cardID, "deletedcard")

	writePooledArtifact(t, artDir, dir, "gone.bin", "x", "deadbeef")

	if _, err := d.reconcileProjectArtifacts(context.Background(), projectID, nil); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if _, err := os.Stat(filepath.Join(artDir, dir)); !os.IsNotExist(err) {
		t.Errorf("inactive card with no manifest entries should be RemoveAll'd, but dir survived")
	}
}

// TestReconcile_KeepsUpToDateFile asserts idempotence: a pooled file whose
// sidecar sha matches the manifest is left untouched (not pruned, not
// re-downloaded). Uses a manifest entry with a matching sha; since the file
// already exists and matches, pass2 has nothing to download.
func TestReconcile_KeepsUpToDateFile(t *testing.T) {
	d, root := newTestDaemon(t)
	projectID := uuid.New()
	cardID := uuid.New()
	artDir := artifactsRoot(root, projectID)
	dir := cardDirName(cardID, "stablecard")

	const sha = "abc123"
	writePooledArtifact(t, artDir, dir, "keep.txt", "body", sha)

	manifest := []protocol.ArtifactRef{{
		ID:         uuid.New(),
		TaskCardID: cardID,
		CardTitle:  "stablecard",
		Filename:   "keep.txt",
		Sha256:     sha,
	}}

	if _, err := d.reconcileProjectArtifacts(context.Background(), projectID, manifest); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(artDir, dir, "keep.txt"))
	if err != nil {
		t.Fatalf("up-to-date file should survive: %v", err)
	}
	if string(got) != "body" {
		t.Errorf("up-to-date file content changed: got %q", got)
	}
}
