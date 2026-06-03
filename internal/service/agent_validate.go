package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

// commandsMaxCount / commandContentMaxBytes mirror the skills caps. Same
// rationale: 20 items × 64 KB keeps every per-(card, agent) plugin tree
// well under the JSONB row size we care about, and bounds the per-run
// snapshot payload the daemon has to pull on claim.
const (
	commandsMaxCount        = 20
	commandContentMaxBytes  = 64 * 1024
	subagentsMaxCount       = 20
	subagentContentMaxBytes = 64 * 1024
	// hooksMaxBytes is the cap on the entire hooks JSON blob. Tighter than
	// per-skill content because hooks are pure JSON config, not prose —
	// 32 KB is more than enough for realistic hook matcher trees.
	hooksMaxBytes = 32 * 1024
)

// dosReservedNames is the (case-insensitive) set of DOS device names that
// Windows refuses to open as a regular file regardless of extension. Any
// skill / command / subagent named one of these would materialize as
// `<plugin>/{skills,commands,agents}/<name>.md` and that path simply
// cannot be written on Windows. Reject at the service layer so the user
// gets a clear error before a daemon write fails opaquely.
var dosReservedNames = map[string]struct{}{
	"con": {}, "prn": {}, "aux": {}, "nul": {},
	"com1": {}, "com2": {}, "com3": {}, "com4": {}, "com5": {},
	"com6": {}, "com7": {}, "com8": {}, "com9": {},
	"lpt1": {}, "lpt2": {}, "lpt3": {}, "lpt4": {}, "lpt5": {},
	"lpt6": {}, "lpt7": {}, "lpt8": {}, "lpt9": {},
}

func isReservedPluginItemName(name string) bool {
	_, bad := dosReservedNames[strings.ToLower(name)]
	return bad
}

func validateCommands(in []CommandInput) error {
	if len(in) > commandsMaxCount {
		return fmt.Errorf("commands: 数量 %d 超过上限 %d", len(in), commandsMaxCount)
	}
	seen := make(map[string]bool, len(in))
	for i, c := range in {
		// skillNameRE is the canonical "filesystem-safe lower-snake" check
		// — daemon mirrors it as defense in depth. Sharing it keeps the
		// alphabet consistent across skills/commands/subagents.
		if !skillNameRE.MatchString(c.Name) {
			return fmt.Errorf("commands[%d].name=%q 非法（必须匹配 ^[a-z][a-z0-9_-]{0,63}$）", i, c.Name)
		}
		if isReservedPluginItemName(c.Name) {
			return fmt.Errorf("commands[%d].name=%q 是 Windows 保留文件名，请换一个", i, c.Name)
		}
		lc := strings.ToLower(c.Name)
		if seen[lc] {
			return fmt.Errorf("commands[%d].name=%q 与前一个 command 重名（大小写不敏感）", i, c.Name)
		}
		seen[lc] = true
		if len(c.Content) > commandContentMaxBytes {
			return fmt.Errorf("commands[%d]=%q content 体积 %d 字节超过单 command 上限 %d", i, c.Name, len(c.Content), commandContentMaxBytes)
		}
	}
	return nil
}

func validateSubagents(in []SubagentInput) error {
	if len(in) > subagentsMaxCount {
		return fmt.Errorf("subagents: 数量 %d 超过上限 %d", len(in), subagentsMaxCount)
	}
	seen := make(map[string]bool, len(in))
	for i, s := range in {
		if !skillNameRE.MatchString(s.Name) {
			return fmt.Errorf("subagents[%d].name=%q 非法（必须匹配 ^[a-z][a-z0-9_-]{0,63}$）", i, s.Name)
		}
		if isReservedPluginItemName(s.Name) {
			return fmt.Errorf("subagents[%d].name=%q 是 Windows 保留文件名，请换一个", i, s.Name)
		}
		lc := strings.ToLower(s.Name)
		if seen[lc] {
			return fmt.Errorf("subagents[%d].name=%q 与前一个 subagent 重名（大小写不敏感）", i, s.Name)
		}
		seen[lc] = true
		if len(s.Content) > subagentContentMaxBytes {
			return fmt.Errorf("subagents[%d]=%q content 体积 %d 字节超过单 subagent 上限 %d", i, s.Name, len(s.Content), subagentContentMaxBytes)
		}
	}
	return nil
}

// validateMCPConfig enforces the shapes the daemon can fold into
// plugin.json.mcpServers without ambiguity. Two acceptable forms:
//
//  1. {"mcpServers": {...}}                — the canonical Claude Code shape.
//  2. {"<server-name>": {...}, ...}        — bare server map (no wrapper).
//
// What we reject: a mix like {"mcpServers": {...}, "<server>": {...}} —
// the daemon can't decide whether the bare keys should be merged into
// mcpServers or kept under whatever the user thought they meant. Failing
// here gives a clear error; the alternative is a silent mis-encode.
func validateMCPConfig(cfg map[string]any) error {
	if len(cfg) == 0 {
		return nil
	}
	_, hasWrapper := cfg["mcpServers"]
	if hasWrapper && len(cfg) > 1 {
		return fmt.Errorf("mcp_config: 不能同时包含 \"mcpServers\" 包装键和其他顶层键（请二选一）")
	}
	return nil
}

// validateHooks enforces the only contract we promise about hooks: it is
// either absent (nil/empty) or a JSON object under the size cap. Shell
// command strings inside are NOT validated — owner self-responsibility
// model (agent owner == runtime owner today).
func validateHooks(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > hooksMaxBytes {
		return fmt.Errorf("hooks: 体积 %d 字节超过上限 %d", len(raw), hooksMaxBytes)
	}
	// Must decode to a JSON object. Anything else (array, string, number)
	// would not produce a usable hooks.json on the daemon side.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return fmt.Errorf("hooks: 必须是 JSON 对象: %w", err)
	}
	return nil
}

// dangerArgs lists CLI flags that the daemon must never pass to the
// underlying agent process — they bypass safety controls.
var dangerArgs = map[string]struct{}{
	"--dangerously-skip-permissions": {},
}

// allowedEnvPrefixes restricts custom_env to vendor-namespaced keys only.
// We allow ANTHROPIC_*, MCP_*, CLAUDE_* and reject everything else so
// agents can't override PATH, LD_PRELOAD, etc.
var allowedEnvPrefixes = []string{"ANTHROPIC_", "MCP_", "CLAUDE_"}

var bannedEnvKeys = map[string]struct{}{
	"PATH":              {},
	"HOME":              {},
	"USER":              {},
	"LD_PRELOAD":        {},
	"LD_LIBRARY_PATH":   {},
	"DYLD_LIBRARY_PATH": {},
}

func validateAgentArgs(args []string) error {
	for _, a := range args {
		if _, bad := dangerArgs[a]; bad {
			return fmt.Errorf("agent: argument %q is forbidden (danger)", a)
		}
	}
	return nil
}

func validateAgentEnv(env map[string]string) error {
	for k := range env {
		if _, bad := bannedEnvKeys[k]; bad {
			return fmt.Errorf("agent: env key %q is forbidden", k)
		}
		ok := false
		for _, p := range allowedEnvPrefixes {
			if strings.HasPrefix(k, p) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("agent: env key %q not in allow-list (must start with one of %v)", k, allowedEnvPrefixes)
		}
	}
	return nil
}

func validateHandle(h string) error {
	if h == "" || len(h) > 32 {
		return errors.New("agent: handle must be 1..32 chars")
	}
	for _, r := range h {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("agent: handle has invalid char %q", r)
	}
	return nil
}

// modelRE is the conservative charset for an agent's claude `--model`
// operand. The first character MUST be alphanumeric so the value can never
// be mistaken for a CLI flag (a leading `-` is rejected); subsequent
// characters allow the punctuation real model aliases use
// (e.g. `claude-opus-4-7`, `claude-3.5-sonnet`, `anthropic.claude:v1`).
// Length cap 64 matches the other name-shaped validators.
var modelRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)

// validateModel guards the free-text agent `Model` field before it reaches
// `claude --model <model>` on the daemon. Empty is allowed: `textOrNull`
// then stores NULL and the daemon's `if task.Model != ""` guard drops the
// flag entirely. A non-empty value must match modelRE — in particular a
// leading `-` is rejected so the value can never be parsed as a separate
// flag if arg ordering ever changes (defense-in-depth against arg injection,
// mirroring the dangerArgs/bannedEnvKeys hardening on the same CLI).
func validateModel(s string) error {
	if s == "" {
		return nil
	}
	if !modelRE.MatchString(s) {
		return fmt.Errorf("agent: model=%q 非法（必须匹配 ^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$，首字符须为字母或数字）", s)
	}
	return nil
}

// validatePluginName accepts the same alphabet as handle (so a handle is
// always a legal default plugin name), plus permits empty string ("derive
// from handle at the daemon"). Length cap 64 matches the daemon-side
// regex defense and is comfortably under any realistic CLI limit.
func validatePluginName(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > 64 {
		return fmt.Errorf("agent: plugin_name must be 1..64 chars")
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' {
			continue
		}
		return fmt.Errorf("agent: plugin_name has invalid char %q", r)
	}
	return nil
}
