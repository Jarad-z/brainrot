//go:build claude_cli

package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// loadSuperpowersSkill reads a SKILL.md from D:/superpowers/skills/<name> and
// returns it as a backend.SkillSpec ready to be passed to Execute. We use the
// real superpowers skills (not a hand-rolled fixture) so the test is
// validating the exact frontmatter/format Claude Code expects in production.
func loadSuperpowersSkill(t *testing.T, name string) backend.SkillSpec {
	t.Helper()
	path := filepath.Join("D:/superpowers/skills", name, "SKILL.md")
	body, err := os.ReadFile(path)
	require.NoError(t, err, "could not read %s — D:/superpowers must exist", path)
	return backend.SkillSpec{Name: name, Content: string(body)}
}

// readSKILLMD reads the SKILL.md the daemon stages under the workdir's
// .claude/ tree (project-scope auto-discovery path under the new no-
// isolation design).
func readSKILLMD(t *testing.T, workdir, skill string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(workdir, ".claude", "skills", skill, "SKILL.md"))
	require.NoError(t, err)
	return string(b)
}

// S4 — daemon writes the SKILL.md exactly where Claude CLI will look for it,
// byte-for-byte. Uses the real superpowers `brainstorming` skill (10 KB)
// instead of a hand-rolled fixture so the format is the production article.
func TestExecute_RealCLI_SkillWrittenToDisk(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	workdir := t.TempDir()
	skill := loadSuperpowersSkill(t, "brainstorming")

	err = b.Execute(ctx, workdir, backend.Task{
		AgentHandle: "smoke-agent",
		Skills:      []backend.SkillSpec{skill},
		TriggerText: "Say hi in one word.",
	}, func(e backend.Event) {})
	require.NoError(t, err)

	got := readSKILLMD(t, workdir, "brainstorming")
	require.Equal(t, skill.Content, got, "SKILL.md must roundtrip byte-for-byte")
}

// S5 — wipe between runs really clears stale skills. Mirrors the
// per-card-workdir reuse scenario where the same workdir is reused
// across runs and an owner who deleted a skill in the brainrot UI must not
// see it lingering on disk on the next run.
func TestExecute_RealCLI_StaleSkillRemovedOnNextRun(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	workdir := t.TempDir()
	first := loadSuperpowersSkill(t, "brainstorming")
	sessionID := uuid.NewString()

	// Run 1: brainstorming present.
	err = b.Execute(ctx, workdir, backend.Task{
		AgentHandle: "smoke-agent",
		SessionID:   sessionID,
		Skills:      []backend.SkillSpec{first},
		TriggerText: "Say hi.",
	}, func(e backend.Event) {})
	require.NoError(t, err)
	require.FileExists(t, filepath.Join(workdir, ".claude", "skills", "brainstorming", "SKILL.md"))

	// Run 2: same workdir, same session, skills=nil. The skill must vanish.
	err = b.Execute(ctx, workdir, backend.Task{
		AgentHandle: "smoke-agent",
		SessionID:   sessionID,
		TriggerText: "Say bye.",
	}, func(e backend.Event) {})
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(workdir, ".claude", "skills", "brainstorming"))
	require.True(t, os.IsNotExist(err), "stale skill must be removed on run 2, got err=%v", err)
}

// S6 — the live verification of plan §6 risk 1: does Claude Code actually
// load skills from <isolated_home>/.claude/skills/? We detect this by
// watching for a `tool_use` event whose tool name is "Skill" and whose
// input refers to our skill.
//
// Single-shot success criterion (per user instruction): the trigger MUST
// nudge Claude strongly enough that one run is sufficient. We use the
// superpowers `brainstorming` skill, whose own description starts with
// "You MUST use this before any creative work" — pairing that with a
// trigger that explicitly asks for help designing a small feature
// produces a near-deterministic Skill invocation.
func TestExecute_RealCLI_ClaudeInvokesSkillTool(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	workdir := t.TempDir()
	skill := loadSuperpowersSkill(t, "brainstorming")

	var (
		mu              sync.Mutex
		toolUseLines    []string
		assistantText   strings.Builder
		sawSkillTool    bool
		sawBrainstorm   bool
	)

	err = b.Execute(ctx, workdir, backend.Task{
		AgentHandle: "smoke-agent",
		Skills:      []backend.SkillSpec{skill},
		// Plain-language trigger that should pattern-match brainstorming's
		// "creative work / designing a feature" description. Asking for help
		// designing something is the canonical brainstorming entry point.
		TriggerText: "I want to design a new feature for my CLI tool that handles config file watching. Help me brainstorm the design before I write any code.",
	}, func(e backend.Event) {
		mu.Lock()
		defer mu.Unlock()
		switch e.Type {
		case "tool_use":
			line := string(e.Payload)
			toolUseLines = append(toolUseLines, line)
			// Parse the assistant-message-shaped payload to find the inner
			// content[0] which carries name + input.
			var msg struct {
				Message struct {
					Content []struct {
						Type  string         `json:"type"`
						Name  string         `json:"name"`
						Input map[string]any `json:"input"`
					} `json:"content"`
				} `json:"message"`
			}
			if err := json.Unmarshal(e.Payload, &msg); err == nil && len(msg.Message.Content) > 0 {
				c := msg.Message.Content[0]
				if strings.EqualFold(c.Name, "Skill") {
					sawSkillTool = true
					if v, ok := c.Input["skill"]; ok {
						if s, ok := v.(string); ok &&
							(strings.EqualFold(s, "brainstorming") ||
								strings.EqualFold(s, "smoke-agent:brainstorming")) {
							sawBrainstorm = true
						}
					}
				}
			}
		case "assistant_text":
			var p struct{ Text string `json:"text"` }
			_ = json.Unmarshal(e.Payload, &p)
			assistantText.WriteString(p.Text)
			assistantText.WriteString("\n")
		}
	})
	require.NoError(t, err)

	mu.Lock()
	defer mu.Unlock()

	// Diagnostics on failure: surface what tool_use lines we actually saw so
	// we can iterate on the trigger if Claude picks a different entry point.
	if !sawSkillTool || !sawBrainstorm {
		t.Logf("assistant_text (truncated to 1 KB):\n%s",
			truncate(assistantText.String(), 1024))
		t.Logf("tool_use events seen: %d", len(toolUseLines))
		for i, l := range toolUseLines {
			t.Logf("  tool_use[%d]: %s", i, truncate(l, 400))
		}
	}

	require.True(t, sawSkillTool,
		"Claude must invoke the Skill tool when our skill is on disk and the trigger matches its description")
	require.True(t, sawBrainstorm,
		"the Skill invocation must target our 'brainstorming' skill specifically")
}

// (Removed) TestExecute_RealCLI_OperatorSkillDoesNotLeak — the no-isolation
// redesign explicitly INVERTS this invariant: agents now inherit the
// operator's ~/.claude (global skills, plugins, hooks, CLAUDE.md). The leak
// test is gone because operator skills leaking IS the design.

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "...[truncated]"
}
