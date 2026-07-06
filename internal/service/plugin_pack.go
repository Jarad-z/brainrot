package service

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
)

// Plugin pack on-disk layout (identical to upstream Claude Code):
//
//   plugin.json                            (required, root)
//   README.md                              (optional)
//   skills/<name>/SKILL.md                 (any number, name regex enforced)
//   skills/<name>/<arbitrary supporting>   (allowed under skills/<name>/)
//   commands/<name>.md                     (any number)
//   agents/<name>.md                       (any number; sub-agents, not brainrot agents)
//   hooks/hooks.json                       (optional)
//
// Anything outside this whitelist (zip entries above plugin root, absolute
// paths, symlinks, unknown top-level dirs) is rejected at validation time
// so the daemon can blindly trust validated blobs.

// Caps mirror agent.skills/commands/subagents/hooks (defense in depth).
const (
	pluginSkillsMaxCount      = 20
	pluginSkillContentMaxByte = 64 * 1024
	pluginCommandsMaxCount    = 20
	pluginCommandsMaxByte     = 64 * 1024
	pluginSubagentsMaxCount   = 20
	pluginSubagentsMaxByte    = 64 * 1024
	pluginHooksMaxByte        = 32 * 1024
	pluginManifestMaxByte     = 16 * 1024
	pluginReadmeMaxByte       = 128 * 1024
	pluginSupportingMaxByte   = 64 * 1024 // any single non-SKILL.md file under skills/<name>/
	pluginZipMaxByte          = 2 * 1024 * 1024
	// pluginZipMaxUncompressed bounds the total uncompressed size of a
	// plugin zip. Used to defeat zip-bombs: a 2 MB upload that lies about
	// per-entry sizes can still claim a tiny per-entry but Sum to GBs.
	// 10 MB is comfortably above any realistic plugin (skills 20×64KB +
	// commands 20×64KB + subagents 20×64KB + hooks 32KB ≈ 4 MB) while
	// rejecting obvious bombs.
	pluginZipMaxUncompressed = 10 * 1024 * 1024
)

var (
	pluginNameRE    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
	pluginVersionRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+){0,2}([-+][0-9A-Za-z.-]+)*$`)
)

// PluginManifest is the validated representation of plugin.json. Only the
// fields we care about server-side are parsed strictly; unknown keys are
// preserved in Raw and round-trip back into the DB unchanged.
type PluginManifest struct {
	Name          string          `json:"name"`
	Version       string          `json:"version"`
	Description   string          `json:"description,omitempty"`
	License       string          `json:"license,omitempty"`
	Homepage      string          `json:"homepage,omitempty"`
	ClaudeCodeMin string          `json:"claude_code_min,omitempty"`
	Raw           json.RawMessage `json:"-"`
}

// PluginPack is the result of unpacking + validating a plugin zip. The
// caller decides what to do with it: store the raw bytes in blob, persist
// the manifest + checksum in DB.
type PluginPack struct {
	Manifest       PluginManifest
	ChecksumSHA256 string
	SizeBytes      int
	// Counts populated for telemetry / UI display; not authoritative.
	SkillCount    int
	CommandCount  int
	SubagentCount int
	HasHooks      bool
}

// ValidatePluginZip parses zipBytes, enforces every safety/size invariant,
// and returns the parsed manifest + sha256. The bytes themselves should
// be persisted unchanged to the blob store after this call returns nil.
func ValidatePluginZip(zipBytes []byte) (*PluginPack, error) {
	if len(zipBytes) > pluginZipMaxByte {
		return nil, fmt.Errorf("plugin zip is %d bytes, max %d", len(zipBytes), pluginZipMaxByte)
	}

	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return nil, fmt.Errorf("zip parse: %w", err)
	}

	// Defense vs zip-bombs: sum the declared uncompressed sizes (no decode
	// yet — cheap header walk). If the sum claims more than our cap we
	// refuse without bothering to decode. Caveat: this trusts the header;
	// the daemon-side overlay's per-entry LimitReader is the second layer
	// that catches a header that LIES about the size.
	var totalUncompressed uint64
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		totalUncompressed += f.UncompressedSize64
		if totalUncompressed > pluginZipMaxUncompressed {
			return nil, fmt.Errorf("plugin zip exceeds total uncompressed cap (%d bytes)", pluginZipMaxUncompressed)
		}
	}

	// Pass 1: index all entries by clean path, reject illegal shapes.
	type entry struct {
		f    *zip.File
		path string // cleaned, slash-separated, no leading /
	}
	entries := make(map[string]*entry, len(zr.File))
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		// Reject symlinks / device files / anything but regular.
		if !f.FileInfo().Mode().IsRegular() {
			return nil, fmt.Errorf("zip entry %q is not a regular file", f.Name)
		}
		// Path normalization — always slash-separated, no .. components,
		// no leading slash.
		p := f.Name
		if strings.ContainsRune(p, '\\') {
			return nil, fmt.Errorf("zip entry %q uses backslashes", f.Name)
		}
		if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "./") {
			return nil, fmt.Errorf("zip entry %q has absolute or leading-dot path", f.Name)
		}
		clean := path.Clean(p)
		if clean == "." || clean == "" {
			return nil, fmt.Errorf("zip entry %q normalizes to empty", f.Name)
		}
		if strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") || clean == ".." {
			return nil, fmt.Errorf("zip entry %q escapes plugin root via %q path segment", f.Name, "..")
		}
		entries[clean] = &entry{f: f, path: clean}
	}

	// plugin.json must exist at the top level.
	manifestEntry, ok := entries["plugin.json"]
	if !ok {
		return nil, fmt.Errorf("plugin.json missing at zip root")
	}
	if manifestEntry.f.UncompressedSize64 > pluginManifestMaxByte {
		return nil, fmt.Errorf("plugin.json is %d bytes, max %d", manifestEntry.f.UncompressedSize64, pluginManifestMaxByte)
	}
	manifestBytes, err := readEntry(manifestEntry.f)
	if err != nil {
		return nil, fmt.Errorf("read plugin.json: %w", err)
	}
	manifest, err := parsePluginManifest(manifestBytes)
	if err != nil {
		return nil, err
	}

	// Walk every entry and reject ones outside the whitelist; count the
	// allowed ones for cap enforcement.
	skillNames := map[string]bool{}
	cmdNames := map[string]bool{}
	subNames := map[string]bool{}
	hasHooks := false

	// First, group entries by allowed top-level category.
	allowedTopFiles := map[string]bool{
		"plugin.json": true,
		"README.md":   true,
	}
	allowedTopDirs := map[string]bool{
		"skills":   true,
		"commands": true,
		"agents":   true,
		"hooks":    true,
	}

	// Sort for deterministic error messages.
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		e := entries[k]
		top, rest, hasSlash := strings.Cut(e.path, "/")
		if !hasSlash {
			// Top-level file.
			if !allowedTopFiles[e.path] {
				return nil, fmt.Errorf("disallowed top-level file %q (only plugin.json and README.md allowed)", e.path)
			}
			if e.path == "README.md" && e.f.UncompressedSize64 > pluginReadmeMaxByte {
				return nil, fmt.Errorf("README.md is %d bytes, max %d", e.f.UncompressedSize64, pluginReadmeMaxByte)
			}
			continue
		}
		if !allowedTopDirs[top] {
			return nil, fmt.Errorf("disallowed top-level directory %q (only skills/, commands/, agents/, hooks/ allowed)", top)
		}

		switch top {
		case "skills":
			name, supportPath, _ := strings.Cut(rest, "/")
			if !pluginNameRE.MatchString(name) {
				return nil, fmt.Errorf("skill name %q must match %s", name, pluginNameRE)
			}
			if isReservedPluginItemName(name) {
				return nil, fmt.Errorf("skill name %q is a Windows reserved name", name)
			}
			if supportPath == "" {
				// rest == name, no slash → loose file directly under skills/
				return nil, fmt.Errorf("skills/%s must be a directory containing SKILL.md", name)
			}
			if supportPath == "SKILL.md" {
				if e.f.UncompressedSize64 > pluginSkillContentMaxByte {
					return nil, fmt.Errorf("skills/%s/SKILL.md is %d bytes, max %d", name, e.f.UncompressedSize64, pluginSkillContentMaxByte)
				}
			} else {
				// Supporting file inside the skill folder.
				if e.f.UncompressedSize64 > pluginSupportingMaxByte {
					return nil, fmt.Errorf("skills/%s/%s is %d bytes, max %d", name, supportPath, e.f.UncompressedSize64, pluginSupportingMaxByte)
				}
				if strings.Contains(supportPath, "..") {
					return nil, fmt.Errorf("skills/%s/%s has illegal '..'", name, supportPath)
				}
			}
			skillNames[name] = true
		case "commands":
			// rest must be "<name>.md" at exactly one level deep.
			if strings.Contains(rest, "/") {
				return nil, fmt.Errorf("commands/%s must be a flat file, not a subdirectory", rest)
			}
			if !strings.HasSuffix(rest, ".md") {
				return nil, fmt.Errorf("commands/%s must end in .md", rest)
			}
			name := strings.TrimSuffix(rest, ".md")
			if !pluginNameRE.MatchString(name) {
				return nil, fmt.Errorf("command name %q must match %s", name, pluginNameRE)
			}
			if isReservedPluginItemName(name) {
				return nil, fmt.Errorf("command name %q is a Windows reserved name", name)
			}
			if e.f.UncompressedSize64 > pluginCommandsMaxByte {
				return nil, fmt.Errorf("commands/%s is %d bytes, max %d", rest, e.f.UncompressedSize64, pluginCommandsMaxByte)
			}
			lc := strings.ToLower(name)
			if cmdNames[lc] {
				return nil, fmt.Errorf("duplicate command %q (case-insensitive)", name)
			}
			cmdNames[lc] = true
		case "agents":
			if strings.Contains(rest, "/") {
				return nil, fmt.Errorf("agents/%s must be a flat file", rest)
			}
			if !strings.HasSuffix(rest, ".md") {
				return nil, fmt.Errorf("agents/%s must end in .md", rest)
			}
			name := strings.TrimSuffix(rest, ".md")
			if !pluginNameRE.MatchString(name) {
				return nil, fmt.Errorf("sub-agent name %q must match %s", name, pluginNameRE)
			}
			if isReservedPluginItemName(name) {
				return nil, fmt.Errorf("sub-agent name %q is a Windows reserved name", name)
			}
			if e.f.UncompressedSize64 > pluginSubagentsMaxByte {
				return nil, fmt.Errorf("agents/%s is %d bytes, max %d", rest, e.f.UncompressedSize64, pluginSubagentsMaxByte)
			}
			lc := strings.ToLower(name)
			if subNames[lc] {
				return nil, fmt.Errorf("duplicate sub-agent %q (case-insensitive)", name)
			}
			subNames[lc] = true
		case "hooks":
			if rest != "hooks.json" {
				return nil, fmt.Errorf("hooks/%s: only hooks/hooks.json is allowed", rest)
			}
			if e.f.UncompressedSize64 > pluginHooksMaxByte {
				return nil, fmt.Errorf("hooks/hooks.json is %d bytes, max %d", e.f.UncompressedSize64, pluginHooksMaxByte)
			}
			// Validate JSON object shape (mirrors validateHooks for agents).
			hb, err := readEntry(e.f)
			if err != nil {
				return nil, fmt.Errorf("read hooks/hooks.json: %w", err)
			}
			var probe map[string]json.RawMessage
			if err := json.Unmarshal(hb, &probe); err != nil {
				return nil, fmt.Errorf("hooks/hooks.json: %w", err)
			}
			hasHooks = true
		}
	}

	if len(skillNames) > pluginSkillsMaxCount {
		return nil, fmt.Errorf("plugin has %d skills, max %d", len(skillNames), pluginSkillsMaxCount)
	}
	if len(cmdNames) > pluginCommandsMaxCount {
		return nil, fmt.Errorf("plugin has %d commands, max %d", len(cmdNames), pluginCommandsMaxCount)
	}
	if len(subNames) > pluginSubagentsMaxCount {
		return nil, fmt.Errorf("plugin has %d sub-agents, max %d", len(subNames), pluginSubagentsMaxCount)
	}

	sum := sha256.Sum256(zipBytes)
	return &PluginPack{
		Manifest:       manifest,
		ChecksumSHA256: hex.EncodeToString(sum[:]),
		SizeBytes:      len(zipBytes),
		SkillCount:     len(skillNames),
		CommandCount:   len(cmdNames),
		SubagentCount:  len(subNames),
		HasHooks:       hasHooks,
	}, nil
}

func parsePluginManifest(b []byte) (PluginManifest, error) {
	var m PluginManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return PluginManifest{}, fmt.Errorf("plugin.json: %w", err)
	}
	if !pluginNameRE.MatchString(m.Name) {
		return PluginManifest{}, fmt.Errorf("plugin.json: name %q must match %s", m.Name, pluginNameRE)
	}
	if !pluginVersionRE.MatchString(m.Version) {
		return PluginManifest{}, fmt.Errorf("plugin.json: version %q must be semver-ish", m.Version)
	}
	if len(m.Description) > 4*1024 {
		return PluginManifest{}, fmt.Errorf("plugin.json: description too long (%d bytes, max %d)", len(m.Description), 4*1024)
	}
	m.Raw = append([]byte(nil), b...)
	return m, nil
}

func readEntry(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	// Caller is responsible for size cap before calling — we still cap the
	// read here as a final guard against malicious uncompressed-size lies.
	return io.ReadAll(io.LimitReader(rc, int64(pluginZipMaxByte)+1))
}
