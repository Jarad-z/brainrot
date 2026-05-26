package claude

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// overlayPlugins materializes the attached plugins on top of the agent's
// own .brainrot-plugin/ tree. Called from writeAgentPlugin AFTER the agent
// intrinsics are written (skills/commands/agents/hooks). Same homeDir+
// pluginRoot semantics.
//
// Conflict resolution rules (matching the spec §3.4):
//   - Agent intrinsic wins on same name → skip the plugin's file (log WARN).
//   - Between plugins, first-attached wins → skip the second occurrence.
//   - Plugin items get a "<plugin-name>__" filesystem prefix so they don't
//     collide visually with intrinsic files. Skill descriptions in the
//     frontmatter are unchanged → model still picks them by description.
//   - hooks/hooks.json: each plugin's hooks merged into the existing file
//     (lifecycle keys concatenated). v1: no de-dup. Agent's entries first,
//     then plugins in attach order.
//
// Per-plugin failures are LOGGED, not fatal. A failed plugin is omitted;
// the task continues with what we did manage to write. This keeps a flaky
// network or one corrupt blob from blocking unrelated work.
func overlayPlugins(pluginRoot string, attachments []backend.PluginAttachment) error {
	if len(attachments) == 0 {
		return nil
	}

	// Index the agent-intrinsic names so we can detect collisions cheaply.
	intrinsicSkills, _ := listDirEntries(filepath.Join(pluginRoot, "skills"))
	intrinsicCmds, _ := listDirEntries(filepath.Join(pluginRoot, "commands"))
	intrinsicSubs, _ := listDirEntries(filepath.Join(pluginRoot, "agents"))
	intrinsic := func(set map[string]bool, name string) bool { return set[strings.ToLower(name)] }

	pluginSeenSkill := map[string]bool{}
	pluginSeenCmd := map[string]bool{}
	pluginSeenSub := map[string]bool{}

	// Process attachments in caller order (= attach-order = first wins).
	for _, a := range attachments {
		if a.CachedZipPath == "" {
			log.Printf("plugin overlay: skip %q (no cached zip)", a.PluginName)
			continue
		}
		if !pluginNameSafe(a.PluginName) {
			log.Printf("plugin overlay: skip %q (unsafe name)", a.PluginName)
			continue
		}

		if err := overlayOnePlugin(pluginRoot, a, overlayCtx{
			intrinsicSkills: intrinsicSkills,
			intrinsicCmds:   intrinsicCmds,
			intrinsicSubs:   intrinsicSubs,
			intrinsic:       intrinsic,
			seenSkill:       pluginSeenSkill,
			seenCmd:         pluginSeenCmd,
			seenSub:         pluginSeenSub,
		}); err != nil {
			log.Printf("plugin overlay: %q: %v", a.PluginName, err)
			continue
		}
	}
	return nil
}

type overlayCtx struct {
	intrinsicSkills map[string]bool
	intrinsicCmds   map[string]bool
	intrinsicSubs   map[string]bool
	intrinsic       func(map[string]bool, string) bool

	seenSkill map[string]bool
	seenCmd   map[string]bool
	seenSub   map[string]bool
}

func overlayOnePlugin(pluginRoot string, a backend.PluginAttachment, oc overlayCtx) error {
	// Final defense-in-depth: re-verify checksum at unpack time. The
	// daemon-level fetcher already verified before atomic-renaming into
	// place, but cache corruption (disk error, parallel mutation) would
	// otherwise be invisible. Cheap relative to the unpack work.
	if a.ChecksumSHA256 != "" {
		got, err := sha256FileHex(a.CachedZipPath)
		if err != nil {
			return fmt.Errorf("read cache: %w", err)
		}
		if got != a.ChecksumSHA256 {
			return fmt.Errorf("checksum mismatch on cached zip")
		}
	}

	zr, err := zip.OpenReader(a.CachedZipPath)
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	defer zr.Close()

	// Sort entries for deterministic conflict-resolution order (within one plugin).
	entries := make([]*zip.File, 0, len(zr.File))
	for _, f := range zr.File {
		if !f.FileInfo().Mode().IsRegular() || f.FileInfo().IsDir() {
			continue
		}
		entries = append(entries, f)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })

	prefix := strings.ToLower(a.PluginName) + "__"

	// Collect this plugin's hooks separately so we can merge into the
	// final hooks/hooks.json after all entries are walked.
	var pluginHooks json.RawMessage

	for _, f := range entries {
		// Reject backslashes BEFORE path.Clean — path.Clean is POSIX-only
		// and leaves backslashes alone, so a Windows-style traversal like
		// "skills/foo/..\..\evil" would slip past the "../" check below and
		// only get normalized later by filepath.Join. Rejecting at the
		// untrusted-name boundary closes the gap.
		if strings.ContainsRune(f.Name, '\\') {
			return fmt.Errorf("zip entry %q contains backslash", f.Name)
		}
		clean := path.Clean(f.Name)
		// Defense in depth: the service already rejected these but the
		// daemon must not trust the zip on disk.
		if strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") || clean == ".." {
			return fmt.Errorf("zip entry %q escapes root via ..", f.Name)
		}
		top, rest, hasSlash := strings.Cut(clean, "/")
		if !hasSlash {
			// plugin.json / README.md at root — skipped (we don't merge
			// metadata; the agent's plugin.json wins).
			continue
		}

		switch top {
		case "skills":
			name, supportPath, _ := strings.Cut(rest, "/")
			if !pluginNameSafe(name) || supportPath == "" {
				continue
			}
			if oc.intrinsic(oc.intrinsicSkills, name) {
				log.Printf("plugin overlay: %q skill %q shadowed by agent intrinsic", a.PluginName, name)
				continue
			}
			key := strings.ToLower(name)
			if oc.seenSkill[prefix+key] {
				continue
			}
			if isFirstWinsCollision(oc.seenSkill, prefix+key) {
				continue
			}
			outDir := filepath.Join(pluginRoot, "skills", prefix+name)
			outPath := filepath.Join(outDir, filepath.FromSlash(supportPath))
			if err := writeEntry(outPath, f, pluginRoot); err != nil {
				return err
			}
			oc.seenSkill[prefix+key] = true
		case "commands":
			// commands/<name>.md only
			if strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".md") {
				continue
			}
			name := strings.TrimSuffix(rest, ".md")
			if !pluginNameSafe(name) {
				continue
			}
			if oc.intrinsic(oc.intrinsicCmds, name) {
				log.Printf("plugin overlay: %q command %q shadowed by agent intrinsic", a.PluginName, name)
				continue
			}
			key := strings.ToLower(name)
			if oc.seenCmd[prefix+key] {
				continue
			}
			outPath := filepath.Join(pluginRoot, "commands", prefix+name+".md")
			if err := writeEntry(outPath, f, pluginRoot); err != nil {
				return err
			}
			oc.seenCmd[prefix+key] = true
		case "agents":
			if strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".md") {
				continue
			}
			name := strings.TrimSuffix(rest, ".md")
			if !pluginNameSafe(name) {
				continue
			}
			if oc.intrinsic(oc.intrinsicSubs, name) {
				log.Printf("plugin overlay: %q sub-agent %q shadowed by agent intrinsic", a.PluginName, name)
				continue
			}
			key := strings.ToLower(name)
			if oc.seenSub[prefix+key] {
				continue
			}
			outPath := filepath.Join(pluginRoot, "agents", prefix+name+".md")
			if err := writeEntry(outPath, f, pluginRoot); err != nil {
				return err
			}
			oc.seenSub[prefix+key] = true
		case "hooks":
			if rest != "hooks.json" {
				continue
			}
			b, err := readZipFile(f)
			if err != nil {
				return err
			}
			pluginHooks = b
		}
	}

	if len(pluginHooks) > 0 {
		if err := mergeHooks(pluginRoot, pluginHooks); err != nil {
			return fmt.Errorf("merge hooks: %w", err)
		}
	}
	return nil
}

// mergeHooks reads the existing hooks/hooks.json (if any) and appends each
// lifecycle event array from `incoming`. Both sides MUST be JSON objects
// whose top-level keys map to arrays — that's the upstream Claude Code
// hooks.json shape. Any other shape on either side is logged and skipped
// (we don't crash the run on a malformed hooks file).
func mergeHooks(pluginRoot string, incoming json.RawMessage) error {
	hooksDir := filepath.Join(pluginRoot, "hooks")
	hooksFile := filepath.Join(hooksDir, "hooks.json")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return err
	}

	current := map[string]json.RawMessage{}
	if existing, err := os.ReadFile(hooksFile); err == nil && len(existing) > 0 {
		if err := json.Unmarshal(existing, &current); err != nil {
			log.Printf("plugin overlay: existing hooks.json malformed, replacing: %v", err)
			current = map[string]json.RawMessage{}
		}
	}

	add := map[string]json.RawMessage{}
	if err := json.Unmarshal(incoming, &add); err != nil {
		log.Printf("plugin overlay: incoming hooks.json malformed, skipping: %v", err)
		return nil
	}

	for k, v := range add {
		if existing, ok := current[k]; ok {
			merged, err := mergeJSONArrays(existing, v)
			if err != nil {
				log.Printf("plugin overlay: hook key %q not an array on both sides, skipping merge: %v", k, err)
				continue
			}
			current[k] = merged
		} else {
			current[k] = v
		}
	}

	b, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(hooksFile, b, 0o600)
}

func mergeJSONArrays(a, b json.RawMessage) (json.RawMessage, error) {
	var arrA, arrB []json.RawMessage
	if err := json.Unmarshal(a, &arrA); err != nil {
		return nil, fmt.Errorf("left not an array")
	}
	if err := json.Unmarshal(b, &arrB); err != nil {
		return nil, fmt.Errorf("right not an array")
	}
	merged := append(arrA, arrB...)
	return json.Marshal(merged)
}

// writeTaskContext writes <workdir>/.agent_context/task_context.md so the
// agent always has a stable on-disk source of truth for the current task
// identifiers and the list of overlaid plugins.
//
// Per spec rev2 §3.4 invariant #5: env-var propagation under --bare is
// unreliable; agents must `grep` this file to learn the task ID.
func writeTaskContext(workdir string, task backend.Task) error {
	dir := filepath.Join(workdir, ".agent_context")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	var pluginList []string
	for _, p := range task.Plugins {
		if p.PluginName == "" {
			continue
		}
		pluginList = append(pluginList, fmt.Sprintf("%s@%s", p.PluginName, p.Version))
	}

	body := fmt.Sprintf(`# Task context

This file is rewritten by the brainrot daemon at every task claim. Parse
the IDs below with grep — environment variables are not propagated
reliably under claude's --bare mode.

**Task ID:** %s
**Project ID:** %s
**Workspace ID:** %s
**Agent ID:** %s
**Agent Handle:** %s
**Attached plugins:** %s

## CLI

%s
`,
		task.TaskCardID,
		task.ProjectID,
		task.WorkspaceID,
		task.AgentID,
		task.AgentHandle,
		formatPluginList(pluginList),
		`The 'brainrot' CLI is available on $PATH. Use 'brainrot --help' for the
full command surface. Common idiom in bash:

    TASK_ID=$(grep -m1 '^\*\*Task ID:\*\*' .agent_context/task_context.md \
                | sed 's/^\*\*Task ID:\*\*[[:space:]]*//')
    brainrot task get "$TASK_ID" --output json`,
	)
	return os.WriteFile(filepath.Join(dir, "task_context.md"), []byte(body), 0o644)
}

func formatPluginList(names []string) string {
	if len(names) == 0 {
		return "(none)"
	}
	return "[" + strings.Join(names, ", ") + "]"
}

// Helpers ------------------------------------------------------------------

// listDirEntries lists the immediate child names of dir as a lowercased
// set. Returns an empty (non-nil) set if dir doesn't exist.
func listDirEntries(dir string) (map[string]bool, error) {
	out := map[string]bool{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return out, err
	}
	for _, e := range entries {
		name := e.Name()
		// commands/<name>.md → strip extension for the key so the collision
		// check is name-against-name.
		name = strings.TrimSuffix(name, ".md")
		out[strings.ToLower(name)] = true
	}
	return out, nil
}

// writeEntryLimit is the maximum bytes any single entry is allowed to
// occupy after decompression. Mirrors the per-skill content cap on the
// server side (64 KB). A zip-bomb that lies about UncompressedSize64
// would otherwise be free to expand without bound through io.Copy.
const writeEntryLimit = 64 * 1024

func writeEntry(outPath string, f *zip.File, pluginRoot string) error {
	// Defense in depth: after filepath.Join + .. checks at the caller, the
	// resulting absolute path must STILL be under pluginRoot. Catches the
	// Windows case where path.Clean (POSIX) leaves backslashes alone but
	// filepath.Join normalizes them, letting an entry like
	// "skills/foo/..\..\evil" survive POSIX cleaning and then escape on
	// disk. We refuse here even though the upper layers should have
	// already caught it.
	absRoot, err := filepath.Abs(pluginRoot)
	if err != nil {
		return err
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absRoot, absOut)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("entry %q escapes plugin root", outPath)
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	w, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	// LimitReader(+1) lets us tell "exactly at cap" from "over cap" so
	// well-sized files don't get a misleading error.
	n, err := io.Copy(w, io.LimitReader(rc, writeEntryLimit+1))
	closeErr := w.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if n > writeEntryLimit {
		// Best-effort cleanup; we wrote up to the cap, so the file exists.
		_ = os.Remove(outPath)
		return fmt.Errorf("entry %q exceeded decompression cap (%d bytes)", outPath, writeEntryLimit)
	}
	return nil
}

func readZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func sha256FileHex(path string) (string, error) {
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

// pluginNameSafe mirrors service-side validation. Cheap regex-less check:
// lowercase letters/digits/underscore/dash only, 1..64 chars.
func pluginNameSafe(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' {
			continue
		}
		if r >= '0' && r <= '9' {
			continue
		}
		if r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

// isFirstWinsCollision is a no-op in v1 (first match wins is captured by
// the seen map itself; this just provides a hook for future "second wins
// with override flag" logic).
func isFirstWinsCollision(_ map[string]bool, _ string) bool { return false }
