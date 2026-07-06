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

// overlayPluginsIntoClaudeDir unpacks each attached plugin's zip into
// <claudeDir>/{skills,commands,agents}/ as LOOSE files, with no namespace
// prefix. Called from stageWorkdirClaudeDir AFTER the agent intrinsics are
// already on disk. The intrinsic{Skills,Cmds,Subs} sets are the names
// already claimed by intrinsics — plugin entries that would collide are
// skipped with a WARN log.
//
// Conflict resolution:
//   - Agent intrinsic always wins on same name → skip the plugin's file.
//   - Between plugins, first-attached wins → skip the second occurrence.
//   - hooks/hooks.json from any plugin is merged into <claudeDir>/settings.json
//     under the "hooks" key (lifecycle arrays concatenated, no de-dup).
//
// Per-plugin failures are LOGGED, not fatal. A failed plugin is omitted;
// the task continues with what we did manage to write. Keeps a flaky cache
// or one corrupt blob from blocking unrelated work.
func overlayPluginsIntoClaudeDir(
	claudeDir string,
	attachments []backend.PluginAttachment,
	intrinsicSkills, intrinsicCmds, intrinsicSubs map[string]bool,
) error {
	if len(attachments) == 0 {
		return nil
	}

	pluginSeenSkill := map[string]bool{}
	pluginSeenCmd := map[string]bool{}
	pluginSeenSub := map[string]bool{}

	for _, a := range attachments {
		if a.CachedZipPath == "" {
			log.Printf("plugin overlay: skip %q (no cached zip)", a.PluginName)
			continue
		}
		if !pluginNameSafe(a.PluginName) {
			log.Printf("plugin overlay: skip %q (unsafe name)", a.PluginName)
			continue
		}

		if err := overlayOnePluginIntoClaudeDir(claudeDir, a, overlayCtx{
			intrinsicSkills: intrinsicSkills,
			intrinsicCmds:   intrinsicCmds,
			intrinsicSubs:   intrinsicSubs,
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

	seenSkill map[string]bool
	seenCmd   map[string]bool
	seenSub   map[string]bool
}

func overlayOnePluginIntoClaudeDir(claudeDir string, a backend.PluginAttachment, oc overlayCtx) error {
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
	defer func() { _ = zr.Close() }()

	// Sort entries for deterministic conflict-resolution order within one plugin.
	entries := make([]*zip.File, 0, len(zr.File))
	for _, f := range zr.File {
		if !f.FileInfo().Mode().IsRegular() || f.FileInfo().IsDir() {
			continue
		}
		entries = append(entries, f)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })

	// Collect this plugin's hooks separately so we can merge into
	// settings.json after all entries are walked.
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
			return fmt.Errorf("zip entry %q escapes root via %q path segment", f.Name, "..")
		}
		top, rest, hasSlash := strings.Cut(clean, "/")
		if !hasSlash {
			// plugin.json / README.md at root — skipped (no metadata
			// surface in project-scope, and the manifest's name is
			// irrelevant once skills are loose files).
			continue
		}

		switch top {
		case "skills":
			name, supportPath, _ := strings.Cut(rest, "/")
			if !pluginNameSafe(name) || supportPath == "" {
				continue
			}
			key := strings.ToLower(name)
			if oc.intrinsicSkills[key] {
				log.Printf("plugin overlay: %q skill %q shadowed by agent intrinsic", a.PluginName, name)
				continue
			}
			if oc.seenSkill[key] {
				continue
			}
			outDir := filepath.Join(claudeDir, "skills", name)
			outPath := filepath.Join(outDir, filepath.FromSlash(supportPath))
			if err := writeEntry(outPath, f, claudeDir); err != nil {
				return err
			}
			// Mark seen on every write so later supporting-file entries
			// for the SAME skill don't bump us out (write all of them),
			// but ALSO so a different plugin with the same skill name
			// loses to this one.
			oc.seenSkill[key] = true
		case "commands":
			// commands/<name>.md only
			if strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".md") {
				continue
			}
			name := strings.TrimSuffix(rest, ".md")
			if !pluginNameSafe(name) {
				continue
			}
			key := strings.ToLower(name)
			if oc.intrinsicCmds[key] {
				log.Printf("plugin overlay: %q command %q shadowed by agent intrinsic", a.PluginName, name)
				continue
			}
			if oc.seenCmd[key] {
				continue
			}
			outPath := filepath.Join(claudeDir, "commands", name+".md")
			if err := writeEntry(outPath, f, claudeDir); err != nil {
				return err
			}
			oc.seenCmd[key] = true
		case "agents":
			if strings.Contains(rest, "/") || !strings.HasSuffix(rest, ".md") {
				continue
			}
			name := strings.TrimSuffix(rest, ".md")
			if !pluginNameSafe(name) {
				continue
			}
			key := strings.ToLower(name)
			if oc.intrinsicSubs[key] {
				log.Printf("plugin overlay: %q sub-agent %q shadowed by agent intrinsic", a.PluginName, name)
				continue
			}
			if oc.seenSub[key] {
				continue
			}
			outPath := filepath.Join(claudeDir, "agents", name+".md")
			if err := writeEntry(outPath, f, claudeDir); err != nil {
				return err
			}
			oc.seenSub[key] = true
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
		if err := mergeHooksIntoSettings(claudeDir, pluginHooks); err != nil {
			return fmt.Errorf("merge hooks: %w", err)
		}
	}
	return nil
}

// writeSettingsHooks creates or rewrites <claudeDir>/settings.json so its
// "hooks" key matches the supplied raw JSON object. Used for the agent's
// own intrinsic hooks (the first writer; plugin hooks layer on top via
// mergeHooksIntoSettings).
//
// Perms are 0o600 because hook commands can carry shell strings worth
// protecting from other local users.
func writeSettingsHooks(claudeDir string, hooks json.RawMessage) error {
	settings, err := readOrInitSettings(claudeDir)
	if err != nil {
		return err
	}
	settings["hooks"] = hooks
	return writeSettings(claudeDir, settings)
}

// mergeHooksIntoSettings reads <claudeDir>/settings.json, deep-merges the
// supplied hooks object into its "hooks" key (lifecycle arrays
// concatenated), and writes the result back. Mirrors the old mergeHooks
// semantics but targets project-scope settings.json instead of the
// plugin-scope hooks/hooks.json (which is not auto-discovered as a
// project hook source).
func mergeHooksIntoSettings(claudeDir string, incoming json.RawMessage) error {
	settings, err := readOrInitSettings(claudeDir)
	if err != nil {
		return err
	}

	current := map[string]json.RawMessage{}
	if raw, ok := settings["hooks"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &current); err != nil {
			log.Printf("plugin overlay: existing settings.json hooks malformed, replacing: %v", err)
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

	mergedRaw, err := json.Marshal(current)
	if err != nil {
		return err
	}
	settings["hooks"] = mergedRaw
	return writeSettings(claudeDir, settings)
}

func readOrInitSettings(claudeDir string) (map[string]json.RawMessage, error) {
	settingsFile := filepath.Join(claudeDir, "settings.json")
	out := map[string]json.RawMessage{}
	existing, err := os.ReadFile(settingsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	if len(existing) == 0 {
		return out, nil
	}
	if err := json.Unmarshal(existing, &out); err != nil {
		log.Printf("plugin overlay: existing settings.json malformed, replacing: %v", err)
		return map[string]json.RawMessage{}, nil
	}
	return out, nil
}

func writeSettings(claudeDir string, settings map[string]json.RawMessage) error {
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(claudeDir, "settings.json"), b, 0o600)
}

// acceptWorkspaceTrust ensures ~/.claude.json's
// projects.<absolute-workdir>.hasTrustDialogAccepted is true, so claude -p
// will actually run project-scope hooks, honor allowed-tools, and load
// .mcp.json servers from <workdir>/.claude/. Without this, those features
// are silently no-op'd under -p (skills themselves load either way).
//
// Idempotent: leaves all other fields on the project entry alone, and
// merges into whatever shape the operator's foreground claude wrote.
//
// Path keying matches what claude itself writes: absolute path with
// forward-slash separators on every platform. We compute the same form
// from `workdir` before lookup/write.
func acceptWorkspaceTrust(workdir string) error {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return fmt.Errorf("user home dir unavailable: %w", err)
	}
	abs, err := filepath.Abs(workdir)
	if err != nil {
		return fmt.Errorf("abs(%s): %w", workdir, err)
	}
	key := filepath.ToSlash(abs)

	path := filepath.Join(home, ".claude.json")
	raw, err := os.ReadFile(path)
	root := map[string]json.RawMessage{}
	switch {
	case err == nil:
		if len(raw) > 0 {
			if jerr := json.Unmarshal(raw, &root); jerr != nil {
				return fmt.Errorf("parse ~/.claude.json: %w", jerr)
			}
		}
	case os.IsNotExist(err):
		// Build a fresh object.
	default:
		return fmt.Errorf("read ~/.claude.json: %w", err)
	}

	projects := map[string]map[string]any{}
	if rawProjects, ok := root["projects"]; ok && len(rawProjects) > 0 {
		if err := json.Unmarshal(rawProjects, &projects); err != nil {
			return fmt.Errorf("parse projects: %w", err)
		}
	}

	entry := projects[key]
	if entry == nil {
		// Minimal shape the claude CLI tolerates. Other fields the CLI
		// expects (history, lastSessionId, etc.) are filled in lazily on
		// first interactive use; we don't need them for -p trust gating.
		entry = map[string]any{
			"allowedTools":                            []any{},
			"history":                                 []any{},
			"mcpContextUris":                          []any{},
			"mcpServers":                              map[string]any{},
			"enabledMcpjsonServers":                   []any{},
			"disabledMcpjsonServers":                  []any{},
			"hasClaudeMdExternalIncludesApproved":     false,
			"hasClaudeMdExternalIncludesWarningShown": false,
		}
	}
	// Idempotent: only write if changing.
	if existing, ok := entry["hasTrustDialogAccepted"].(bool); ok && existing {
		return nil
	}
	entry["hasTrustDialogAccepted"] = true
	projects[key] = entry

	projectsRaw, err := json.Marshal(projects)
	if err != nil {
		return err
	}
	root["projects"] = projectsRaw

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}

	// Write atomically: writing ~/.claude.json non-atomically races with
	// the operator's interactive claude session that's almost certainly
	// reading the file. Same dir → atomic rename is safe.
	tmp := path + ".brainrot.tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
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

// writeProjectClaudeMD writes <workdir>/CLAUDE.md describing the directory
// conventions for the agent. claude auto-loads a CLAUDE.md at the cwd root in
// headless (-p) mode without requiring trust acceptance, so this is the
// daemon's channel for telling the agent how its working directory is laid
// out — replacing the old approach of injecting the same text into the prompt
// on every turn (which re-sent it even when resuming).
//
// The static conventions (inputs/, outputs/) are always written. The Assets /
// cross-card Artifacts pool paths live OUTSIDE cwd and are reachable by the
// agent only because the daemon passes them via --add-dir; we surface their
// paths here so the agent knows where to look (claude does NOT auto-load a
// CLAUDE.md from an --add-dir'd directory, so the path must be named here).
//
// shouldSkipForArtifacts (daemon package) excludes this root CLAUDE.md from
// artifact upload — it is daemon scaffolding, not agent output.
func writeProjectClaudeMD(workdir string, task backend.Task) error {
	var b strings.Builder
	b.WriteString(`# Working directory conventions

This file is written by the brainrot daemon. It describes how your working
directory is organized.

- ` + "`inputs/`" + ` — assets provided for THIS run (downloaded by the daemon).
  Treat as read-only; it is wiped and refilled at the start of every run, so
  do not store anything here you want to keep.
- ` + "`outputs/`" + ` — write your results here. Files you write anywhere in
  this working directory (root or subdirectories) are persisted and uploaded
  as this card's outputs after the run; ` + "`outputs/`" + ` is the conventional
  place to put them.
- Files persist across runs of this card (except ` + "`inputs/`" + `), so you
  can build on what a previous run on this card produced.
- Ignore dot-directories (e.g. ` + "`.claude/`, `.agent_context/`" + `) and this
  ` + "`CLAUDE.md`" + ` — they are daemon/CLI scaffolding, not your output.
`)
	if task.AssetsDir != "" {
		b.WriteString("\n## Project assets\n\n")
		b.WriteString("Read-only reference files for this project are available at:\n\n")
		b.WriteString("    " + task.AssetsDir + "\n\n")
		b.WriteString("Use LS or Glob to discover what's there.\n")
	}
	if task.ArtifactsDir != "" {
		b.WriteString("\n## Cross-card artifacts\n\n")
		b.WriteString("Outputs from this project's other task cards (and your own card's\nprior runs) are mirrored read-only at:\n\n")
		b.WriteString("    " + task.ArtifactsDir + "\n\n")
		b.WriteString("Each subdirectory there is one card's outputs. Treat as project memory.\n")
	}
	return os.WriteFile(filepath.Join(workdir, "CLAUDE.md"), []byte(b.String()), 0o644)
}

// writeTaskContext writes <workdir>/.agent_context/task_context.md so the
// agent always has a stable on-disk source of truth for the current task
// identifiers and the list of overlaid plugins.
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
the IDs below with grep — environment variables are not reliably
propagated by every shell wrapper between the daemon and the agent.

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

// writeEntryLimit is the maximum bytes any single entry is allowed to
// occupy after decompression. Mirrors the per-skill content cap on the
// server side (64 KB). A zip-bomb that lies about UncompressedSize64
// would otherwise be free to expand without bound through io.Copy.
const writeEntryLimit = 64 * 1024

// writeEntry copies one zip file entry to outPath, refusing to write
// anywhere outside `root`. `root` is the trust boundary the caller wants
// enforced (e.g. <workdir>/.claude/ when overlaying plugins).
func writeEntry(outPath string, f *zip.File, root string) error {
	// Defense in depth: after filepath.Join + .. checks at the caller, the
	// resulting absolute path must STILL be under root. Catches the
	// Windows case where path.Clean (POSIX) leaves backslashes alone but
	// filepath.Join normalizes them, letting an entry like
	// "skills/foo/..\..\evil" survive POSIX cleaning and then escape on
	// disk.
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	absOut, err := filepath.Abs(outPath)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absRoot, absOut)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("entry %q escapes root", outPath)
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
