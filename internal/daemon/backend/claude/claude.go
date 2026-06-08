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
	// Standard headless invocation with full auto-discovery. claude scans the
	// spawn cwd's .claude/{skills,commands,agents}/ and .claude/settings.json
	// for project-scope skills/commands/subagents/hooks; the daemon stages
	// these into <workdir>/.claude/ before spawning. The operator's ~/.claude
	// is inherited as-is, so globally installed plugins, hooks, and CLAUDE.md
	// also load (this is intentional — accepted trade-off after dropping the
	// per-task isolated HOME).
	//
	// Re-validate the snapshot's custom env/args against the same allowlist
	// the service enforces on agent create/update, BEFORE building cmd.Env /
	// args. The daemon must never trust a snapshot — a cloned/forked agent
	// can carry an unvalidated row past the service validator, and we spawn
	// with bypassPermissions by default, so a banned env key or a
	// --dangerously-skip-permissions arg is RCE-on-host. Refuse the run on
	// violation rather than spawn claude with it.
	if err := validateSnapshotArgs(task.CustomArgs); err != nil {
		return err
	}
	if err := validateSnapshotEnv(task.CustomEnv); err != nil {
		return err
	}
	args := []string{"-p", "--output-format", "stream-json", "--input-format", "stream-json", "--verbose"}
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
	// empirically on claude 2.1.150). With no isolated HOME, jsonl lives under
	// the operator's real ~/.claude/projects/.
	isResume := false
	if task.SessionID != "" {
		operatorHome, _ := os.UserHomeDir()
		if operatorHome != "" {
			jsonlPath := filepath.Join(
				operatorHome, ".claude", "projects",
				encodeClaudeCwd(workdir),
				task.SessionID+".jsonl",
			)
			if _, statErr := os.Stat(jsonlPath); statErr == nil {
				args = append(args, "--resume", task.SessionID)
				isResume = true
			} else {
				args = append(args, "--session-id", task.SessionID)
			}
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

	// Stage the workdir's .claude/ tree (intrinsic skills/commands/subagents/
	// hooks + unpacked attached plugins) so Claude Code's project-scope
	// auto-discovery picks everything up at startup. Also pre-accepts the
	// workspace trust dialog for this cwd so project hooks, allowed-tools,
	// and .mcp.json servers are not silently disabled under -p (verified
	// empirically: claude 2.1.152 will load skills under -p but skip
	// trust-gated features unless ~/.claude.json's
	// projects.<cwd>.hasTrustDialogAccepted is true).
	if err := stageWorkdirClaudeDir(workdir, task); err != nil {
		return err
	}

	// Always write the per-task context file so the agent can resolve the
	// current task IDs via grep. Path is .agent_context/task_context.md —
	// outside .claude/ so the wipe-on-stage doesn't touch it.
	if err := writeTaskContext(workdir, task); err != nil {
		// Non-fatal: agent can still run, just without the convenience file.
		log.Printf("writeTaskContext: %v", err)
	}

	// Write the workdir-root CLAUDE.md describing the directory conventions
	// (inputs/, outputs/, assets/artifacts paths). claude auto-loads it in -p
	// mode. Outside .claude/ so the wipe-on-stage doesn't touch it; excluded
	// from artifact upload by shouldSkipForArtifacts.
	if err := writeProjectClaudeMD(workdir, task); err != nil {
		// Non-fatal: agent can still run, just without the conventions file.
		log.Printf("writeProjectClaudeMD: %v", err)
	}

	cmd := exec.CommandContext(ctx, c.BinaryPath, args...)
	cmd.Dir = workdir
	configureProcAttr(cmd) // own process group / job so we can kill the whole tree on cancel
	// No HOME isolation: subprocess inherits operator env so ~/.claude
	// auto-discovery, OAuth keychain reads, and globally installed plugins
	// all work via their normal code paths. The OAuth-token bridge below
	// remains as belt-and-suspenders: if the operator's keychain read fails
	// (e.g., headless server with no DPAPI access), we fall back to reading
	// .credentials.json directly and injecting ANTHROPIC_AUTH_TOKEN.
	//
	// IMPORTANT: OAuth-issued tokens (format "sk-ant-oat01-...") must be
	// passed via ANTHROPIC_AUTH_TOKEN (bearer), NOT ANTHROPIC_API_KEY.
	// Empirically (claude 2.1.150): the CLI rejects an oat01 token in
	// ANTHROPIC_API_KEY with "Invalid API key · Fix external API key", but
	// accepts the same string in ANTHROPIC_AUTH_TOKEN. ANTHROPIC_API_KEY is
	// reserved for direct API keys (format "sk-ant-api03-...").
	baseEnv := os.Environ()
	// Prepend the brainrot CLI binary's directory to PATH so agents can
	// invoke `brainrot ...` from inside their workdir without the operator
	// having to manage PATH themselves. The brainrot-coordination skill
	// promises this in its CLAUDE.md, so this is load-bearing — without it,
	// every multi-agent orchestration command in that skill fails with
	// "command not found".
	//
	// Resolution precedence:
	//   1. BRAINROT_CLI_BIN env override (operator-set)
	//   2. exec.LookPath("brainrot") — works if operator already has it on PATH
	//   3. Sibling of the daemon binary itself (brainrot.exe and daemon.exe
	//      are built together from backend/, so they usually sit side by side)
	if path := resolveBrainrotBin(); path != "" {
		baseEnv = prependPathDir(baseEnv, filepath.Dir(path))
	} else {
		log.Printf("brainrot CLI not found (BRAINROT_CLI_BIN unset, not in PATH, no sibling of daemon binary); agents in this daemon won't be able to call `brainrot`")
	}
	// Skill-listing budget: claude defaults to 1% of context window
	// (~10 KB on a 1M window), which is too small once the operator has
	// any meaningful set of plugins/user-scope skills installed (gstack +
	// superpowers alone push past 60 skills). When the listing overflows,
	// claude drops entire descriptions on the skills it has called LEAST,
	// which always includes the brainrot-coordination skills we just
	// staged — they get stripped to bare names and the model can't grep
	// them. Set a generous 50 KB budget so descriptions survive at the
	// scales we see in practice. Operator overrides still win because we
	// don't clobber if the env var is already set.
	if !envHasKey(baseEnv, "SLASH_COMMAND_TOOL_CHAR_BUDGET") {
		baseEnv = append(baseEnv, "SLASH_COMMAND_TOOL_CHAR_BUDGET=50000")
	}
	if !envHasKey(baseEnv, "ANTHROPIC_API_KEY") && !envHasKey(baseEnv, "ANTHROPIC_AUTH_TOKEN") {
		if srcHome, err := os.UserHomeDir(); err == nil && srcHome != "" {
			credsPath := filepath.Join(srcHome, ".claude", ".credentials.json")
			if tok, err := readOAuthAccessToken(credsPath); err == nil {
				baseEnv = append(baseEnv, "ANTHROPIC_AUTH_TOKEN="+tok)
			}
			// Silent on failure: with no isolation the keychain path
			// usually works without this fallback. Logging every miss
			// would be noisy.
		}
	}
	cmd.Env = mergeEnv(baseEnv, task.CustomEnv)

	// Inject BRAINROT_TOKEN + BRAINROT_SERVER_URL last so they cannot be
	// shadowed by anything in task.CustomEnv. The agent-owner-supplied
	// custom_env is whitelisted server-side to ANTHROPIC_*/MCP_*/CLAUDE_*
	// prefixes anyway, but defense-in-depth: keep the brainrot CLI's auth
	// inputs entirely under daemon control.
	if task.BrainrotToken != "" {
		cmd.Env = append(cmd.Env, "BRAINROT_TOKEN="+task.BrainrotToken)
	}
	// Server URL injection: the agent's `brainrot ...` CLI defaults to
	// localhost:8080. In production that won't be right (daemon might be on
	// a different host), so prefer the daemon's own configured server URL
	// passed through BRAINROT_SERVER_URL_FOR_AGENT (or fall back to the
	// daemon's own BRAINROT_SERVER_URL if set). In dev where everything is
	// on localhost:8080, the CLI default already works so this is mostly a
	// no-op.
	if v := os.Getenv("BRAINROT_SERVER_URL_FOR_AGENT"); v != "" {
		cmd.Env = append(cmd.Env, "BRAINROT_SERVER_URL="+v)
	}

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

	// Kill the WHOLE agent process tree on cancel/return — not just claude.exe.
	// exec.CommandContext's implicit cancel kills only the direct child; the
	// agent's tool children (bash/node/ffmpeg/MCP servers) would survive with
	// the workdir as CWD and keep the .brainrot_lock held, bricking the next run
	// on this card with "workdir busy". configureProcAttr grouped them; the
	// killer tears the group down.
	killer := newProcessKiller()
	if err := killer.assign(cmd); err != nil {
		log.Printf("claude.Execute: assign process killer run=%s: %v", task.RunID, err)
	}
	killDone := make(chan struct{})
	defer func() {
		close(killDone)
		killer.kill() // belt-and-suspenders sweep on every return path; idempotent
	}()
	go func() {
		select {
		case <-ctx.Done():
			killer.kill() // prompt teardown the moment cancel happens
		case <-killDone:
		}
	}()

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
	// NOTE: the per-project assets dir and cross-card artifacts dir paths used
	// to be injected here. They now live in the workdir-root CLAUDE.md
	// (writeProjectClaudeMD), which claude auto-loads in -p mode — so the
	// agent gets them once via CLAUDE.md instead of re-sent in the prompt on
	// every turn. Do not re-add them here, or the agent receives the paths
	// twice.
	//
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

// resolveBrainrotBin finds the brainrot CLI binary, returning an absolute path
// to a regular file or "" if not found. Precedence: BRAINROT_CLI_BIN env >
// $PATH > sibling of the running daemon binary. Directory or non-file paths
// are rejected at every step — the caller takes filepath.Dir() of the result
// to build a PATH entry, so a directory would silently prepend its *parent*.
func resolveBrainrotBin() string {
	isFile := func(p string) bool {
		fi, err := os.Stat(p)
		return err == nil && !fi.IsDir()
	}
	if p := os.Getenv("BRAINROT_CLI_BIN"); p != "" && isFile(p) {
		return p
	}
	if p, err := exec.LookPath("brainrot"); err == nil && isFile(p) {
		return p
	}
	// Fallback: sibling of the daemon binary. Use os.Executable rather than
	// os.Args[0] — args[0] can be a relative path or a shimmed name on
	// Windows.
	if self, err := os.Executable(); err == nil {
		name := "brainrot"
		// Windows daemon binary is daemon.exe; the CLI sibling is brainrot.exe.
		if strings.HasSuffix(strings.ToLower(self), ".exe") {
			name = "brainrot.exe"
		}
		candidate := filepath.Join(filepath.Dir(self), name)
		if isFile(candidate) {
			return candidate
		}
	}
	return ""
}

// prependPathDir returns a copy of env with dir prepended to the PATH entry
// (creating it if absent). Handles Windows's case-insensitive PATH variants
// (`Path`, `PATH`, `path`) by matching with strings.EqualFold.
//
// An empty dir is a no-op: prepending "" with the OS separator would insert an
// empty path entry, which Windows interprets as the current working directory
// — a classic search-path injection vector. Today only one caller passes a
// resolved path, but the guard makes the helper safe for future callers.
func prependPathDir(env []string, dir string) []string {
	if dir == "" {
		return env
	}
	out := make([]string, len(env))
	copy(out, env)
	sep := string(os.PathListSeparator)
	for i, kv := range out {
		eq := strings.IndexByte(kv, '=')
		if eq < 0 {
			continue
		}
		if strings.EqualFold(kv[:eq], "PATH") {
			out[i] = kv[:eq] + "=" + dir + sep + kv[eq+1:]
			return out
		}
	}
	return append(out, "PATH="+dir)
}

// dangerArgs / allowedEnvPrefixes / bannedEnvKeys mirror the authoritative
// service-side allowlist (internal/service/agent_validate.go) as defense in
// depth. The service validates custom_env / custom_args on agent
// create/update, but the daemon must NEVER trust a snapshot's contents:
// there is at least one in-tree path that re-inserts cloned agents bypassing
// the service validator (ProjectMarketplace.ForkTemplate), and the daemon
// spawns claude with --permission-mode bypassPermissions by default, so an
// unvalidated env key or a --dangerously-skip-permissions arg is
// RCE-on-host. Re-validate here, before building cmd.Env / args, and refuse
// the run on any violation — same rationale as the name-regex check below.
// Kept as independent copies (not an import of the service package) so the
// daemon binary does not pull in the whole service layer.
var dangerArgs = map[string]struct{}{
	"--dangerously-skip-permissions": {},
}

var allowedEnvPrefixes = []string{"ANTHROPIC_", "MCP_", "CLAUDE_"}

var bannedEnvKeys = map[string]struct{}{
	"PATH":              {},
	"HOME":              {},
	"USER":              {},
	"LD_PRELOAD":        {},
	"LD_LIBRARY_PATH":   {},
	"DYLD_LIBRARY_PATH": {},
}

// validateSnapshotArgs rejects any custom arg the daemon must never pass to
// the claude CLI (they bypass safety controls). Mirrors
// service.validateAgentArgs.
func validateSnapshotArgs(args []string) error {
	for _, a := range args {
		if _, bad := dangerArgs[a]; bad {
			return fmt.Errorf("snapshot custom_args: argument %q is forbidden (danger)", a)
		}
	}
	return nil
}

// validateSnapshotEnv rejects banned keys (PATH/HOME/LD_PRELOAD/...) and any
// key outside the vendor-namespaced allowlist (ANTHROPIC_*/MCP_*/CLAUDE_*),
// so a snapshot can't override the process environment. Mirrors
// service.validateAgentEnv.
func validateSnapshotEnv(env map[string]string) error {
	for k := range env {
		if _, bad := bannedEnvKeys[k]; bad {
			return fmt.Errorf("snapshot custom_env: key %q is forbidden", k)
		}
		ok := false
		for _, p := range allowedEnvPrefixes {
			if strings.HasPrefix(k, p) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("snapshot custom_env: key %q not in allow-list (must start with one of %v)", k, allowedEnvPrefixes)
		}
	}
	return nil
}

// skillNameRE is duplicated from internal/service/agent.go as defense in
// depth: the service is the authoritative validator, but the daemon must
// never trust a snapshot's contents — a malformed or malicious name like
// "../etc" could otherwise escape skillsRoot via filepath.Join.
var skillNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// commandNameRE / subagentNameRE share skillNameRE's alphabet. Kept as
// separate vars so future product moves (e.g. relaxing one) don't quietly
// drag the others along. Defense in depth, same rationale as skillNameRE.
var commandNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
var subagentNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// stageWorkdirClaudeDir wipes <workdir>/.claude/ and rewrites it from the
// task snapshot. Both UI-defined agent intrinsics (Skills / Commands /
// Subagents / Hooks) and unpacked attached plugins land in the same tree as
// LOOSE files at canonical project-scope paths, with no namespace prefix:
//
//	<workdir>/.claude/
//	├── skills/<name>/SKILL.md
//	├── commands/<name>.md
//	├── agents/<name>.md
//	└── settings.json        {"hooks": {...}}    (only when hooks present)
//
// Why these paths: claude scans them automatically at startup (no --bare,
// no --plugin-dir), keyed off the spawn cwd. So a skill at
// <workdir>/.claude/skills/dispatch/SKILL.md becomes /dispatch — a bare
// slash command, indistinguishable from a hand-authored project skill.
//
// Why wipe first: the per-(card, agent) workdir is reused across runs, so
// stale files from a prior agent config would otherwise linger and load
// alongside the current snapshot. Each run regenerates from scratch.
//
// Collision rules: agent intrinsic always wins over any plugin's same-named
// file (intrinsics are written first; plugin entries that would clobber are
// skipped with a WARN log). Between plugins, first-attached wins, mirroring
// the prior behavior of overlayPlugins.
//
// Trust-dialog pre-acceptance: also writes hasTrustDialogAccepted: true to
// ~/.claude.json's projects.<workdir> entry. Without this, claude -p
// silently skips hooks / allowed-tools / .mcp.json from the workdir
// (verified empirically on claude 2.1.152). Skills themselves load without
// it; the other three trust-gated features do not.
func stageWorkdirClaudeDir(workdir string, task backend.Task) error {
	claudeDir := filepath.Join(workdir, ".claude")
	if err := os.RemoveAll(claudeDir); err != nil {
		return fmt.Errorf("wipe %s: %w", claudeDir, err)
	}
	if err := os.MkdirAll(claudeDir, 0o755); err != nil {
		return err
	}

	intrinsicSkills := make(map[string]bool, len(task.Skills))
	intrinsicCmds := make(map[string]bool, len(task.Commands))
	intrinsicSubs := make(map[string]bool, len(task.Subagents))

	// 1. Intrinsic skills → <claudeDir>/skills/<name>/SKILL.md
	if len(task.Skills) > 0 {
		skillsRoot := filepath.Join(claudeDir, "skills")
		if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
			return err
		}
		for _, s := range task.Skills {
			if !skillNameRE.MatchString(s.Name) {
				return fmt.Errorf("skill %q: invalid name", s.Name)
			}
			lc := strings.ToLower(s.Name)
			if intrinsicSkills[lc] {
				return fmt.Errorf("skill name conflict (case-insensitive): %q", s.Name)
			}
			intrinsicSkills[lc] = true
			dir := filepath.Join(skillsRoot, s.Name)
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(s.Content), 0o644); err != nil {
				return err
			}
		}
	}

	// 2. Intrinsic commands → <claudeDir>/commands/<name>.md
	if len(task.Commands) > 0 {
		commandsRoot := filepath.Join(claudeDir, "commands")
		if err := os.MkdirAll(commandsRoot, 0o755); err != nil {
			return err
		}
		for _, c := range task.Commands {
			if !commandNameRE.MatchString(c.Name) {
				return fmt.Errorf("command %q: invalid name", c.Name)
			}
			lc := strings.ToLower(c.Name)
			if intrinsicCmds[lc] {
				return fmt.Errorf("command name conflict (case-insensitive): %q", c.Name)
			}
			intrinsicCmds[lc] = true
			if err := os.WriteFile(filepath.Join(commandsRoot, c.Name+".md"), []byte(c.Content), 0o644); err != nil {
				return err
			}
		}
	}

	// 3. Intrinsic subagents → <claudeDir>/agents/<name>.md
	if len(task.Subagents) > 0 {
		agentsRoot := filepath.Join(claudeDir, "agents")
		if err := os.MkdirAll(agentsRoot, 0o755); err != nil {
			return err
		}
		for _, s := range task.Subagents {
			if !subagentNameRE.MatchString(s.Name) {
				return fmt.Errorf("subagent %q: invalid name", s.Name)
			}
			lc := strings.ToLower(s.Name)
			if intrinsicSubs[lc] {
				return fmt.Errorf("subagent name conflict (case-insensitive): %q", s.Name)
			}
			intrinsicSubs[lc] = true
			if err := os.WriteFile(filepath.Join(agentsRoot, s.Name+".md"), []byte(s.Content), 0o644); err != nil {
				return err
			}
		}
	}

	// 4. Intrinsic hooks → <claudeDir>/settings.json under the "hooks" key.
	// Project-scope hooks must live in settings.json (verified per docs +
	// empirical spike): <claudeDir>/hooks/hooks.json is the PLUGIN-scope
	// path and is not auto-discovered as a project hook source.
	if len(task.Hooks) > 0 && !rawIsEmptyJSONObject(task.Hooks) {
		if err := writeSettingsHooks(claudeDir, task.Hooks); err != nil {
			return err
		}
	}

	// 5. Intrinsic MCP config → <workdir>/.mcp.json (project root, NOT
	// inside .claude/). Per docs, claude auto-discovers .mcp.json at the
	// project root when launched from that cwd. Wipe the file first in
	// case a prior run left a stale config; if MCPConfig is empty we just
	// don't write a new one.
	mcpFile := filepath.Join(workdir, ".mcp.json")
	if err := os.Remove(mcpFile); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("wipe %s: %w", mcpFile, err)
	}
	if len(task.MCPConfig) > 0 {
		if err := writeMCPConfig(workdir, task.MCPConfig); err != nil {
			return err
		}
	}

	// 6. Attached plugins: unpack into the same <claudeDir>/ tree.
	// Intrinsic-wins / first-attached-wins / hooks-merge handled inside.
	if err := overlayPluginsIntoClaudeDir(claudeDir, task.Plugins, intrinsicSkills, intrinsicCmds, intrinsicSubs); err != nil {
		return err
	}

	// 7. Pre-accept workspace trust dialog so project-scope hooks,
	// allowed-tools, and .mcp.json servers actually fire under -p.
	if err := acceptWorkspaceTrust(workdir); err != nil {
		log.Printf("acceptWorkspaceTrust(%s): %v", workdir, err)
		// Non-fatal: skills still load. Hooks / allowed-tools / mcp may
		// silently no-op, which downstream code can observe and handle.
	}

	return nil
}

// writeMCPConfig writes <workdir>/.mcp.json. Accepts either the bare
// {serverName: cfg, ...} shape OR a wrapped {"mcpServers": {...}} shape;
// the latter is unwrapped before write since .mcp.json itself uses the
// wrapped form (claude expects "mcpServers" as the top-level key).
//
// The wrapping ambiguity comes from the same UI form being able to feed
// both plugin.json's mcpServers fold-in (used to need wrapping) and the
// .mcp.json file (always wrapped). Daemon-side normalization keeps the
// service from caring.
func writeMCPConfig(workdir string, cfg map[string]any) error {
	var servers any
	if inner, ok := cfg["mcpServers"]; ok && len(cfg) == 1 {
		servers = inner
	} else {
		servers = cfg
	}
	out := map[string]any{"mcpServers": servers}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(workdir, ".mcp.json"), b, 0o600)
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

// readOAuthAccessToken reads the operator's Claude Code OAuth credentials
// file (typically ~/.claude/.credentials.json) and returns the current
// access token. Used by Execute as a belt-and-suspenders fallback for
// populating ANTHROPIC_AUTH_TOKEN in the subprocess env when the operator's
// keychain path isn't reachable (e.g., headless server with no DPAPI).
// Without --bare the CLI normally reads keychain on its own.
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

