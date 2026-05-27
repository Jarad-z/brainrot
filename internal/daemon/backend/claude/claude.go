package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

type Backend struct {
	BinaryPath string

	mu         sync.Mutex
	stdin      io.WriteCloser
	stderrTail *StderrTail
}

func New() (*Backend, error) {
	p, err := exec.LookPath("claude")
	if err != nil {
		return nil, errors.New("claude CLI not found in PATH")
	}
	return &Backend{BinaryPath: p, stderrTail: NewStderrTail(8 * 1024)}, nil
}

func (c *Backend) Execute(ctx context.Context, workdir string, task backend.Task, onEvent func(backend.Event)) error {
	// --bare disables auto-discovery of hooks, skills, plugins, MCP servers,
	// CLAUDE.md, and auto memory. We re-inject everything the agent needs as
	// a single Claude Code plugin tree under --plugin-dir — skills, commands,
	// subagents, hooks, and MCP servers all live in that one tree. See
	// docs/superpowers/specs/2026-05-23-bare-plugin-dir-isolation-design.md
	// and https://code.claude.com/docs/en/headless#start-faster-with-bare-mode
	args := []string{"-p", "--bare", "--output-format", "stream-json", "--input-format", "stream-json", "--verbose"}
	if task.Model != "" {
		args = append(args, "--model", task.Model)
	}
	// Session id is server-assigned at enqueue time (see service.resumeSession).
	// claude 2.1.150 rejects --session-id + --resume together unless
	// --fork-session is also passed ("Error: --session-id can only be used with
	// --continue or --resume if --fork-session is also specified"). So pass
	// EITHER --session-id (first run, name the jsonl <UUID>.jsonl) OR --resume
	// (subsequent run, continue from <UUID>.jsonl) — never both. We decide by
	// stat'ing the jsonl. Path follows claude's own convention:
	// $HOME/.claude/projects/<encoded-cwd>/<UUID>.jsonl where encoded-cwd =
	// the spawn cwd with every non-alphanumeric char replaced by '-' (verified
	// empirically on claude 2.1.150).
	isResume := false
	if task.SessionID != "" {
		jsonlPath := filepath.Join(
			workdir, ".claude_home", ".claude", "projects",
			encodeClaudeCwd(workdir),
			task.SessionID+".jsonl",
		)
		if _, statErr := os.Stat(jsonlPath); statErr == nil {
			args = append(args, "--resume", task.SessionID)
			isResume = true
		} else {
			args = append(args, "--session-id", task.SessionID)
		}
	}
	// Path A (see docs/approval-path-a-and-b.md): brainrot spawns claude with
	// bypassPermissions by default so agents can actually write files. The
	// per-tool approval protocol assumed by older code does not exist on the
	// stream-json wire — without this flag, tool calls silently fail with a
	// synthetic "you haven't granted it yet" error and the run still reports
	// success. Deny-rules / --disallowedTools wiring is intentionally deferred
	// (interface preserved via task.CustomArgs for now).
	if !hasPermissionModeFlag(task.CustomArgs) {
		args = append(args, "--permission-mode", "bypassPermissions")
	}
	// Grant read access to the per-project assets directory which lives
	// outside cwd. Without --add-dir the CLI's path-allowlist rejects
	// Read / LS / Glob calls targeting paths outside workdir, even if the
	// agent knows the path from the system prompt.
	if task.AssetsDir != "" {
		args = append(args, "--add-dir", task.AssetsDir)
	}
	// Same treatment for the cross-card artifact pool — read-only window
	// into outputs produced by every task card in this project.
	if task.ArtifactsDir != "" {
		args = append(args, "--add-dir", task.ArtifactsDir)
	}
	args = append(args, task.CustomArgs...)

	// Isolate the claude subprocess from the daemon operator's ~/.claude so
	// global plugins, SessionStart hooks, memory, and prior session history
	// don't leak into agent runs. We copy over .claude/.claude.json (which
	// carries the CLI's auth credentials) so the subprocess can still talk to
	// the Anthropic API.
	isolatedHome := filepath.Join(workdir, ".claude_home")
	pluginDir, err := seedIsolatedHome(isolatedHome, task)
	if err != nil {
		return err
	}
	if pluginDir != "" {
		args = append(args, "--plugin-dir", pluginDir)
	}

	// Always write the per-task context file so the agent can resolve the
	// current task IDs via grep even when no plugins are overlaid. See spec
	// rev2 §3.4 invariant #5: env var propagation under --bare is unreliable.
	if err := writeTaskContext(workdir, task); err != nil {
		// Non-fatal: agent can still run, just without the convenience file.
		log.Printf("writeTaskContext: %v", err)
	}

	cmd := exec.CommandContext(ctx, c.BinaryPath, args...)
	cmd.Dir = workdir
	baseEnv := isolateClaudeEnv(os.Environ(), isolatedHome)
	// Bridge OAuth credentials into the subprocess. --bare skips OAuth /
	// keychain reads (https://code.claude.com/docs/en/headless), so without
	// this the subprocess errors "Not logged in". We extract the access
	// token from the OPERATOR's ~/.claude/.credentials.json (not the
	// isolated HOME's copy — that one may be a stale seed) and inject it.
	//
	// IMPORTANT: OAuth-issued tokens (format "sk-ant-oat01-...") must be
	// passed via ANTHROPIC_AUTH_TOKEN (bearer), NOT ANTHROPIC_API_KEY.
	// Empirically (claude 2.1.150): the CLI rejects an oat01 token in
	// ANTHROPIC_API_KEY with "Invalid API key · Fix external API key", but
	// accepts the same string in ANTHROPIC_AUTH_TOKEN. ANTHROPIC_API_KEY is
	// reserved for direct API keys (format "sk-ant-api03-...").
	//
	// Precedence: if the operator already set ANTHROPIC_API_KEY OR
	// ANTHROPIC_AUTH_TOKEN in their env, that wins (they're explicitly
	// telling us how to authenticate). If .credentials.json is missing or
	// malformed, we log and let --bare fail loudly rather than silently
	// working around it.
	if !envHasKey(baseEnv, "ANTHROPIC_API_KEY") && !envHasKey(baseEnv, "ANTHROPIC_AUTH_TOKEN") {
		if srcHome, err := os.UserHomeDir(); err == nil && srcHome != "" {
			credsPath := filepath.Join(srcHome, ".claude", ".credentials.json")
			if tok, err := readOAuthAccessToken(credsPath); err == nil {
				baseEnv = append(baseEnv, "ANTHROPIC_AUTH_TOKEN="+tok)
			} else {
				log.Printf("oauth bridge: skipping ANTHROPIC_AUTH_TOKEN injection: %v", err)
			}
		}
	}
	cmd.Env = mergeEnv(baseEnv, task.CustomEnv)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		return err
	}

	c.mu.Lock()
	c.stdin = stdin
	c.mu.Unlock()

	go c.stderrTail.Consume(stderr)

	go func() {
		defer func() {
			c.mu.Lock()
			if c.stdin != nil {
				_ = c.stdin.Close()
				c.stdin = nil
			}
			c.mu.Unlock()
		}()
		writeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		_ = writeStreamJSONInput(writeCtx, stdin, task, isResume)
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1<<20), 16<<20)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		ev, err := parseClaudeStreamLine(line)
		if err != nil {
			continue
		}
		onEvent(ev)
	}
	if waitErr := cmd.Wait(); waitErr != nil {
		return fmt.Errorf("claude exited: %w; stderr: %s", waitErr, c.stderrTail.Snapshot())
	}
	return nil
}

// hasPermissionModeFlag reports whether the operator already passed
// --permission-mode (in either `--permission-mode X` or `--permission-mode=X`
// form) via task.CustomArgs, so the default bypassPermissions is not applied
// on top.
func hasPermissionModeFlag(args []string) bool {
	for _, a := range args {
		if a == "--permission-mode" || strings.HasPrefix(a, "--permission-mode=") {
			return true
		}
	}
	return false
}

func (c *Backend) WriteApproval(approvalID string, decision backend.ApprovalDecision) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stdin == nil {
		return
	}
	resp := map[string]any{
		"type":        "permission_response",
		"approval_id": approvalID,
		"decision":    string(decision),
	}
	b, _ := json.Marshal(resp)
	b = append(b, '\n')
	_, _ = c.stdin.Write(b)
}

func writeStreamJSONInput(ctx context.Context, w io.Writer, task backend.Task, isResume bool) error {
	prompt := buildPrompt(task, isResume)
	msg := map[string]any{
		"type": "user",
		"message": map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "text", "text": prompt}},
		},
	}
	b, _ := json.Marshal(msg)
	b = append(b, '\n')
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(b)
		done <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-done:
		return err
	}
}

func buildPrompt(task backend.Task, isResume bool) string {
	out := ""
	if task.Instructions != "" {
		out += "# System instructions\n" + task.Instructions + "\n\n"
	}
	// Tell the agent where the per-project reference files live. We list
	// only the path, not the filenames — the agent can LS / Glob when it
	// actually needs to look something up, keeping the prompt length stable
	// as the asset pool grows.
	if task.AssetsDir != "" {
		out += "# Project assets\n"
		out += "Reference files for this project are available at:\n"
		out += task.AssetsDir + "\n"
		out += "Use LS or Glob to discover what's there. Treat the directory as read-only.\n\n"
	}
	// Cross-card artifact pool: this project's other task cards' outputs.
	// Each subdirectory <cardShort>-<title>/ corresponds to one card.
	// This card's OWN outputs are also mirrored here (so the agent can
	// refer to its own previous runs in a uniform way alongside sibling
	// cards). Read-only; treat as project memory.
	if task.ArtifactsDir != "" {
		out += "# Cross-card artifacts\n"
		out += "Outputs from this project's task cards (including your own card's prior runs) are at:\n"
		out += task.ArtifactsDir + "\n"
		out += "Each subdirectory <cardShort>-<title>/ contains one card's outputs.\n"
		out += "Use LS or Glob to discover; treat as read-only project memory.\n\n"
	}
	// History is only included for fresh sessions. When resuming (jsonl exists
	// locally and --resume was passed), the Claude CLI rehydrates the
	// conversation from local jsonl, so re-sending history would duplicate
	// context. task.SessionID is now always set at enqueue time, so we can't
	// use it as the freshness signal — use the daemon's stat result instead.
	if !isResume && len(task.History) > 0 {
		out += "# Recent history\n"
		for _, h := range task.History {
			out += "[" + h.Role + "] " + h.Content + "\n"
		}
		out += "\n"
	}
	out += "# Current request\n" + task.TriggerText + "\n"
	return out
}

// encodeClaudeCwd matches the Claude CLI's encoding for the per-cwd jsonl
// directory: every byte that is not [A-Za-z0-9] becomes '-'. Verified
// empirically on claude 2.1.150 against absolute Windows paths like
// "D:\tmp\foo" → "D--tmp-foo" and paths containing underscores like
// "ws_card" → "ws-card" (underscore is non-alphanumeric in this encoding).
func encodeClaudeCwd(path string) string {
	b := make([]byte, len(path))
	for i := 0; i < len(path); i++ {
		c := path[i]
		switch {
		case c >= '0' && c <= '9', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
			b[i] = c
		default:
			b[i] = '-'
		}
	}
	return string(b)
}

func mergeEnv(base []string, custom map[string]string) []string {
	out := append([]string(nil), base...)
	for k, v := range custom {
		out = append(out, k+"="+v)
	}
	return out
}

// envHasKey reports whether `KEY=...` appears anywhere in env.
func envHasKey(env []string, key string) bool {
	prefix := key + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

// seedIsolatedHome creates the per-(card, agent) scratch HOME, copies the
// claude CLI auth files from the daemon operator's real HOME, and writes
// the agent plugin tree. Returns the path to the plugin root (suitable for
// --plugin-dir) or "" when the agent has no skills.
//
// What we copy:
//   - $HOME/.claude.json          (CLI state / preferences, NOT the .claude/ dir)
//   - $HOME/.claude/.credentials.json  (OAuth credentials, if present)
//
// What we DELIBERATELY DO NOT copy:
//   - $HOME/.claude/projects/     ← session jsonl directory. Leaving it absent
//     means Claude CLI builds up its OWN session history under this isolated
//     HOME, which is exactly what we want: same (card, agent) reuses workdir +
//     HOME across runs, so the jsonl persists locally and --resume works.
//   - $HOME/.claude/plugins/, hooks, etc.
//
// This function is idempotent: calling it on a HOME that already has
// .claude.json and .credentials.json from a previous run is safe — they get
// overwritten with the operator's current versions, so credential refreshes
// propagate on the next run.
func seedIsolatedHome(homeDir string, task backend.Task) (string, error) {
	if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755); err != nil {
		return "", err
	}
	srcHome, err := os.UserHomeDir()
	if err == nil && srcHome != "" {
		copyIfExists(filepath.Join(srcHome, ".claude.json"), filepath.Join(homeDir, ".claude.json"))
		copyIfExists(filepath.Join(srcHome, ".claude", ".credentials.json"), filepath.Join(homeDir, ".claude", ".credentials.json"))
	}
	return writeAgentPlugin(homeDir, task)
}

// skillNameRE is duplicated from internal/service/agent.go as defense in
// depth: the service is the authoritative validator, but the daemon must
// never trust a snapshot's contents — a malformed or malicious name like
// "../etc" could otherwise escape skillsRoot via filepath.Join.
var skillNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// pluginNameRE mirrors validatePluginName in internal/service/agent.go: same
// alphabet as agent handles, length 1..64. Defense in depth — the service is
// authoritative, but the daemon must not trust snapshot contents (a tampered
// PluginName like "../escape" could otherwise reach the plugin manifest dir
// via filepath.Join).
// Character class mirrors service-layer validatePluginName: any Unicode
// letter or digit, plus underscore and dash. \p{L} covers letters
// (incl. CJK like 脚本); \p{N} covers digits in all scripts to match the
// service-layer use of unicode.IsDigit. ASCII a-zA-Z0-9 are a strict
// subset of \p{L}\p{N} but kept explicit for grep-ability.
var pluginNameRE = regexp.MustCompile(`^[a-zA-Z0-9_\-\p{L}\p{N}]{1,64}$`)

// commandNameRE / subagentNameRE share skillNameRE's alphabet. Kept as
// separate vars so future product moves (e.g. relaxing one) don't quietly
// drag the others along. Defense in depth, same rationale as skillNameRE.
var commandNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
var subagentNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// derivePluginName returns the plugin name to write into plugin.json. Empty
// PluginName means "derive from AgentHandle". AgentHandle is itself guarded
// by the service-layer validator; both are re-validated here as defense in
// depth before any filesystem write.
func derivePluginName(task backend.Task) (string, error) {
	name := task.PluginName
	if name == "" {
		name = task.AgentHandle
	}
	if !pluginNameRE.MatchString(name) {
		return "", fmt.Errorf("plugin name %q: invalid (must match %s)", name, pluginNameRE)
	}
	return name, nil
}

// writeAgentPlugin materializes the agent as a single Claude Code plugin
// tree under <homeDir>/.brainrot-plugin/. Returns the absolute path of the
// plugin root (suitable for --plugin-dir), or "" when the agent has nothing
// to load — no skills, commands, subagents, hooks, or MCP servers — in
// which case --plugin-dir must NOT be passed.
//
// Layout (per https://code.claude.com/docs/en/plugins):
//
//	<homeDir>/.brainrot-plugin/
//	├── .claude-plugin/
//	│   └── plugin.json        {"name": "<derived>", "mcpServers": {...}}
//	├── skills/<name>/SKILL.md
//	├── commands/<name>.md
//	├── agents/<name>.md
//	└── hooks/hooks.json       (only when task.Hooks is a non-empty object)
//
// MCP fold-in: the per-agent MCP config (task.MCPConfig) is embedded in
// plugin.json under "mcpServers" rather than written to a separate
// .mcp.json + --mcp-config flag. One delivery channel, one tree.
//
// Because per-card-workdir reuses the same isolated HOME across runs for
// the same (card, agent), we RemoveAll the plugin root first so stale
// content from a prior config does not linger. We also clean up the LEGACY
// auto-discovery location at <homeDir>/.claude/skills/ — older daemon
// versions wrote there; with --bare on the CLI side it would no longer be
// loaded anyway, but stale files on disk are still a footgun. The sibling
// .credentials.json under <homeDir>/.claude/ is preserved.
func writeAgentPlugin(homeDir string, task backend.Task) (string, error) {
	pluginRoot := filepath.Join(homeDir, ".brainrot-plugin")
	if err := os.RemoveAll(pluginRoot); err != nil {
		return "", err
	}
	// Defense-in-depth: blow away the legacy skills subtree only (not all of
	// <homeDir>/.claude/ — that holds .credentials.json).
	if err := os.RemoveAll(filepath.Join(homeDir, ".claude", "skills")); err != nil {
		return "", err
	}

	hasMCP := len(task.MCPConfig) > 0
	hasHooks := len(task.Hooks) > 0 && !rawIsEmptyJSONObject(task.Hooks)
	hasPlugins := false
	for _, p := range task.Plugins {
		if p.CachedZipPath != "" {
			hasPlugins = true
			break
		}
	}
	hasAnything := len(task.Skills) > 0 ||
		len(task.Commands) > 0 ||
		len(task.Subagents) > 0 ||
		hasHooks ||
		hasMCP ||
		hasPlugins
	if !hasAnything {
		return "", nil
	}

	pluginName, err := derivePluginName(task)
	if err != nil {
		return "", err
	}

	// Manifest dir + plugin.json (with optional mcpServers fold-in).
	manifestDir := filepath.Join(pluginRoot, ".claude-plugin")
	if err := os.MkdirAll(manifestDir, 0o755); err != nil {
		return "", err
	}
	manifest := map[string]any{"name": pluginName}
	if hasMCP {
		// task.MCPConfig is the raw user-provided MCP config object. The
		// Claude Code plugin spec keys it as "mcpServers" inside plugin.json.
		// If the user already wrapped their config with that key, unwrap to
		// avoid {"mcpServers":{"mcpServers":{...}}}.
		if inner, ok := task.MCPConfig["mcpServers"]; ok && len(task.MCPConfig) == 1 {
			manifest["mcpServers"] = inner
		} else {
			manifest["mcpServers"] = task.MCPConfig
		}
	}
	manifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(filepath.Join(manifestDir, "plugin.json"), manifestBytes, 0o644); err != nil {
		return "", err
	}

	// skills/<name>/SKILL.md.
	if len(task.Skills) > 0 {
		skillsRoot := filepath.Join(pluginRoot, "skills")
		if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
			return "", err
		}
		seen := make(map[string]bool, len(task.Skills))
		for _, s := range task.Skills {
			if !skillNameRE.MatchString(s.Name) {
				return "", fmt.Errorf("skill %q: invalid name", s.Name)
			}
			lc := strings.ToLower(s.Name)
			if seen[lc] {
				return "", fmt.Errorf("skill name conflict (case-insensitive): %q", s.Name)
			}
			seen[lc] = true
			dir := filepath.Join(skillsRoot, s.Name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(s.Content), 0o644); err != nil {
				return "", err
			}
		}
	}

	// commands/<name>.md.
	if len(task.Commands) > 0 {
		commandsRoot := filepath.Join(pluginRoot, "commands")
		if err := os.MkdirAll(commandsRoot, 0o755); err != nil {
			return "", err
		}
		seen := make(map[string]bool, len(task.Commands))
		for _, c := range task.Commands {
			if !commandNameRE.MatchString(c.Name) {
				return "", fmt.Errorf("command %q: invalid name", c.Name)
			}
			lc := strings.ToLower(c.Name)
			if seen[lc] {
				return "", fmt.Errorf("command name conflict (case-insensitive): %q", c.Name)
			}
			seen[lc] = true
			if err := os.WriteFile(filepath.Join(commandsRoot, c.Name+".md"), []byte(c.Content), 0o644); err != nil {
				return "", err
			}
		}
	}

	// agents/<name>.md.
	if len(task.Subagents) > 0 {
		agentsRoot := filepath.Join(pluginRoot, "agents")
		if err := os.MkdirAll(agentsRoot, 0o755); err != nil {
			return "", err
		}
		seen := make(map[string]bool, len(task.Subagents))
		for _, s := range task.Subagents {
			if !subagentNameRE.MatchString(s.Name) {
				return "", fmt.Errorf("subagent %q: invalid name", s.Name)
			}
			lc := strings.ToLower(s.Name)
			if seen[lc] {
				return "", fmt.Errorf("subagent name conflict (case-insensitive): %q", s.Name)
			}
			seen[lc] = true
			if err := os.WriteFile(filepath.Join(agentsRoot, s.Name+".md"), []byte(s.Content), 0o644); err != nil {
				return "", err
			}
		}
	}

	// hooks/hooks.json — verbatim, more restrictive perms (0o600) since
	// hooks can carry sensitive shell command strings.
	if hasHooks {
		hooksRoot := filepath.Join(pluginRoot, "hooks")
		if err := os.MkdirAll(hooksRoot, 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(hooksRoot, "hooks.json"), []byte(task.Hooks), 0o600); err != nil {
			return "", err
		}
	}

	// Plugin overlay on top of agent intrinsics. Per spec rev2 §3.4:
	// agent intrinsics win on name conflict; between plugins, first-attached
	// wins; namespace prefix '<plugin>__' on disk; hooks concatenated.
	if err := overlayPlugins(pluginRoot, task.Plugins); err != nil {
		return "", err
	}

	return pluginRoot, nil
}

// rawIsEmptyJSONObject mirrors service.isEmptyJSONObject — daemon must not
// trust snapshot contents and we don't want to import the service package
// here. Cheap whitespace+brace scan; falls back to "non-empty" on anything
// it doesn't recognize as a bare {}.
func rawIsEmptyJSONObject(raw []byte) bool {
	sawOpen := false
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		case '{':
			if sawOpen {
				return false
			}
			sawOpen = true
		case '}':
			return sawOpen
		default:
			return false
		}
	}
	return false
}

func copyIfExists(src, dst string) {
	in, err := os.ReadFile(src)
	if err != nil {
		return
	}
	_ = os.WriteFile(dst, in, 0o600)
}

// readOAuthAccessToken reads the operator's Claude Code OAuth credentials
// file (typically ~/.claude/.credentials.json) and returns the current
// access token. Used by Execute to populate ANTHROPIC_AUTH_TOKEN in the
// subprocess env, because --bare mode skips OAuth/keychain reads (see
// https://code.claude.com/docs/en/headless and the spec at
// docs/superpowers/specs/2026-05-23-bare-plugin-dir-isolation-design.md).
//
// The access token has format "sk-ant-oat01-..." (OAuth Access Token).
// Empirically on CLI 2.1.150, this token is accepted via ANTHROPIC_AUTH_TOKEN
// (the bearer-token slot) but rejected via ANTHROPIC_API_KEY (which is only
// for real api03 keys), despite the upstream docs naming API_KEY. Token
// refresh is handled by the operator's foreground Claude Code process — the
// daemon just reads whatever the latest refresh wrote.
func readOAuthAccessToken(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read credentials %s: %w", path, err)
	}
	var creds struct {
		ClaudeAiOauth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &creds); err != nil {
		return "", fmt.Errorf("parse credentials %s: %w", path, err)
	}
	if creds.ClaudeAiOauth.AccessToken == "" {
		return "", fmt.Errorf("credentials %s: missing claudeAiOauth.accessToken (operator may be on Bedrock/Vertex or not logged in)", path)
	}
	return creds.ClaudeAiOauth.AccessToken, nil
}

// isolateClaudeEnv strips env vars that point the claude CLI at the daemon
// operator's personal config (plugins, hooks, memory, session history) and
// replaces them with a per-run scratch dir, so each agent run starts from a
// clean Claude Code state.
func isolateClaudeEnv(base []string, homeDir string) []string {
	stripped := map[string]bool{
		"HOME":               true,
		"USERPROFILE":        true,
		"APPDATA":            true,
		"LOCALAPPDATA":       true,
		"XDG_CONFIG_HOME":    true,
		"XDG_DATA_HOME":      true,
		"XDG_CACHE_HOME":     true,
		"CLAUDE_CONFIG_DIR":  true,
		"CLAUDE_HOME":        true,
		"CLAUDE_PLUGIN_ROOT": true,
	}
	out := make([]string, 0, len(base)+8)
	for _, kv := range base {
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			out = append(out, kv)
			continue
		}
		if stripped[kv[:eq]] {
			continue
		}
		out = append(out, kv)
	}
	out = append(out,
		"HOME="+homeDir,
		"USERPROFILE="+homeDir,
		"APPDATA="+filepath.Join(homeDir, "AppData", "Roaming"),
		"LOCALAPPDATA="+filepath.Join(homeDir, "AppData", "Local"),
		"XDG_CONFIG_HOME="+filepath.Join(homeDir, ".config"),
		"XDG_DATA_HOME="+filepath.Join(homeDir, ".local", "share"),
		"XDG_CACHE_HOME="+filepath.Join(homeDir, ".cache"),
		"CLAUDE_CONFIG_DIR="+filepath.Join(homeDir, ".claude"),
	)
	return out
}
