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
	sessionID  string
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
	args := []string{"-p", "--output-format", "stream-json", "--input-format", "stream-json", "--verbose"}
	if task.Model != "" {
		args = append(args, "--model", task.Model)
	}
	if task.SessionID != "" {
		args = append(args, "--resume", task.SessionID)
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
	args = append(args, task.CustomArgs...)

	if mcpPath, err := WriteMCPConfig(workdir, task.MCPConfig); err == nil && mcpPath != "" {
		args = append(args, "--mcp-config", mcpPath)
	}

	cmd := exec.CommandContext(ctx, c.BinaryPath, args...)
	cmd.Dir = workdir
	// Isolate the claude subprocess from the daemon operator's ~/.claude so
	// global plugins, SessionStart hooks, memory, and prior session history
	// don't leak into agent runs. We copy over .claude/.claude.json (which
	// carries the CLI's auth credentials) so the subprocess can still talk to
	// the Anthropic API.
	isolatedHome := filepath.Join(workdir, ".claude_home")
	if err := seedIsolatedHome(isolatedHome, task); err != nil {
		return err
	}
	cmd.Env = mergeEnv(isolateClaudeEnv(os.Environ(), isolatedHome), task.CustomEnv)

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
		_ = writeStreamJSONInput(writeCtx, stdin, task)
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1<<20), 16<<20)
	loggedResume := false
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		ev, sess, err := parseClaudeStreamLine(line)
		if err != nil {
			continue
		}
		if sess != "" {
			if !loggedResume {
				log.Printf("claude session: requested_resume=%q actual_session=%q match=%v",
					task.SessionID, sess, task.SessionID != "" && task.SessionID == sess)
				loggedResume = true
			}
			c.mu.Lock()
			c.sessionID = sess
			c.mu.Unlock()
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

func (c *Backend) SessionID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

func writeStreamJSONInput(ctx context.Context, w io.Writer, task backend.Task) error {
	prompt := buildPrompt(task)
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

func buildPrompt(task backend.Task) string {
	out := ""
	if task.Instructions != "" {
		out += "# System instructions\n" + task.Instructions + "\n\n"
	}
	// History is only included for fresh sessions. When resuming
	// (SessionID != ""), the Claude CLI rehydrates the conversation
	// from local jsonl, so re-sending history would duplicate context.
	if task.SessionID == "" && len(task.History) > 0 {
		out += "# Recent history\n"
		for _, h := range task.History {
			out += "[" + h.Role + "] " + h.Content + "\n"
		}
		out += "\n"
	}
	out += "# Current request\n" + task.TriggerText + "\n"
	return out
}

func mergeEnv(base []string, custom map[string]string) []string {
	out := append([]string(nil), base...)
	for k, v := range custom {
		out = append(out, k+"="+v)
	}
	return out
}

// seedIsolatedHome creates the per-(card, agent) scratch HOME and copies the
// claude CLI auth files from the daemon operator's real HOME, so the subprocess
// inherits login state but nothing else (no plugins, hooks, memory).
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
func seedIsolatedHome(homeDir string, task backend.Task) error {
	if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755); err != nil {
		return err
	}
	srcHome, err := os.UserHomeDir()
	if err == nil && srcHome != "" {
		copyIfExists(filepath.Join(srcHome, ".claude.json"), filepath.Join(homeDir, ".claude.json"))
		copyIfExists(filepath.Join(srcHome, ".claude", ".credentials.json"), filepath.Join(homeDir, ".claude", ".credentials.json"))
	}
	return writeAgentSkills(homeDir, task.Skills)
}

// skillNameRE is duplicated from internal/service/agent.go as defense in
// depth: the service is the authoritative validator, but the daemon must
// never trust a snapshot's contents — a malformed or malicious name like
// "../etc" could otherwise escape skillsRoot via filepath.Join.
var skillNameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

// writeAgentSkills materializes the agent's skill bundles under
// <homeDir>/.claude/skills/<name>/SKILL.md so the isolated Claude CLI picks
// them up the same way it would picks up user-installed skills.
//
// Because per-card-workdir reuses the same isolated HOME across runs for
// the same (card, agent), we RemoveAll the skills root first — otherwise
// stale skills from a prior config would linger after a delete.
func writeAgentSkills(homeDir string, skills []backend.SkillSpec) error {
	skillsRoot := filepath.Join(homeDir, ".claude", "skills")
	if err := os.RemoveAll(skillsRoot); err != nil {
		return err
	}
	if len(skills) == 0 {
		return nil
	}
	if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
		return err
	}
	seen := make(map[string]bool, len(skills))
	for _, s := range skills {
		if !skillNameRE.MatchString(s.Name) {
			return fmt.Errorf("skill %q: invalid name", s.Name)
		}
		lc := strings.ToLower(s.Name)
		if seen[lc] {
			return fmt.Errorf("skill name conflict (case-insensitive): %q", s.Name)
		}
		seen[lc] = true
		dir := filepath.Join(skillsRoot, s.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(s.Content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func copyIfExists(src, dst string) {
	in, err := os.ReadFile(src)
	if err != nil {
		return
	}
	_ = os.WriteFile(dst, in, 0o600)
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
