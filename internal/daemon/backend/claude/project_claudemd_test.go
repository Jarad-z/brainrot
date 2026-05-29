package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// TestWriteProjectClaudeMD_WritesConventions asserts the daemon drops a
// CLAUDE.md at the workdir root describing the directory conventions
// (inputs/, outputs/) so the agent picks them up via claude's automatic
// CLAUDE.md loading instead of via prompt-text injection.
func TestWriteProjectClaudeMD_WritesConventions(t *testing.T) {
	wd := t.TempDir()
	task := backend.Task{
		AssetsDir:    filepath.Join(wd, "..", "assets"),
		ArtifactsDir: filepath.Join(wd, "..", "artifacts"),
	}

	if err := writeProjectClaudeMD(wd, task); err != nil {
		t.Fatalf("writeProjectClaudeMD: %v", err)
	}

	b, err := os.ReadFile(filepath.Join(wd, "CLAUDE.md"))
	if err != nil {
		t.Fatalf("CLAUDE.md should exist at workdir root: %v", err)
	}
	body := string(b)

	for _, want := range []string{"inputs/", "outputs/"} {
		if !strings.Contains(body, want) {
			t.Errorf("CLAUDE.md should mention the %q convention; got:\n%s", want, body)
		}
	}
	// The cross-card artifacts pool path must be discoverable from CLAUDE.md
	// (it lives outside cwd and is reachable via --add-dir).
	if !strings.Contains(body, task.ArtifactsDir) {
		t.Errorf("CLAUDE.md should mention the artifacts dir path %q; got:\n%s", task.ArtifactsDir, body)
	}
	if !strings.Contains(body, task.AssetsDir) {
		t.Errorf("CLAUDE.md should mention the assets dir path %q; got:\n%s", task.AssetsDir, body)
	}
}

// TestWriteProjectClaudeMD_OmitsEmptyDirs asserts that when AssetsDir /
// ArtifactsDir are empty (project has none), CLAUDE.md still writes the static
// inputs/outputs conventions but omits the empty-path sections cleanly.
func TestWriteProjectClaudeMD_OmitsEmptyDirs(t *testing.T) {
	wd := t.TempDir()
	if err := writeProjectClaudeMD(wd, backend.Task{}); err != nil {
		t.Fatalf("writeProjectClaudeMD: %v", err)
	}
	b, err := os.ReadFile(filepath.Join(wd, "CLAUDE.md"))
	if err != nil {
		t.Fatalf("CLAUDE.md should exist: %v", err)
	}
	body := string(b)
	if !strings.Contains(body, "outputs/") {
		t.Errorf("static conventions must still be present; got:\n%s", body)
	}
	// No dangling "available at:\n\n" with an empty path line.
	if strings.Contains(body, "available at:\n\n") {
		t.Errorf("empty dir paths should not leave a blank path section; got:\n%s", body)
	}
}

// TestBuildPrompt_NoLongerInjectsDirPaths asserts the dir-path information was
// MOVED out of the prompt text and into CLAUDE.md — buildPrompt must not
// re-inject "Project assets" / "Cross-card artifacts" sections, or the agent
// would receive the paths twice (once in CLAUDE.md, once in the prompt).
func TestBuildPrompt_NoLongerInjectsDirPaths(t *testing.T) {
	task := backend.Task{
		AssetsDir:    `D:\some\assets`,
		ArtifactsDir: `D:\some\artifacts`,
		TriggerText:  "do the thing",
	}
	got := buildPrompt(task, false)
	for _, banned := range []string{"Project assets", "Cross-card artifacts", `D:\some\assets`, `D:\some\artifacts`} {
		if strings.Contains(got, banned) {
			t.Errorf("buildPrompt must no longer inject %q (moved to CLAUDE.md); got:\n%s", banned, got)
		}
	}
	if !strings.Contains(got, "do the thing") {
		t.Errorf("trigger text must still appear; got:\n%s", got)
	}
}
