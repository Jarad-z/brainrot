//go:build e2e

package e2e

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/internal/service"
)

// skillsRecorderBackend wraps a fake event script but also records the
// task.Skills it sees and writes them to disk the same way the real
// claude backend does — so e2e can verify the full
// service→snapshot→daemon→backend path delivers Skills end-to-end.
type skillsRecorderBackend struct {
	mu       sync.Mutex
	script   []backend.Event
	homeRoot string // filepath.Join(workdir, ".claude_home")
	gotSkills []backend.SkillSpec
	done      chan struct{}
}

func (b *skillsRecorderBackend) Execute(ctx context.Context, workdir string, task backend.Task, onEvent func(backend.Event)) error {
	b.mu.Lock()
	b.homeRoot = filepath.Join(workdir, ".claude_home")
	b.gotSkills = append([]backend.SkillSpec(nil), task.Skills...)
	b.mu.Unlock()

	// Mirror what real Backend.Execute would do for skills: ensure the dir
	// exists and write each SKILL.md. We deliberately keep this small and
	// self-contained so the e2e can run without the real `claude` CLI.
	if err := os.MkdirAll(filepath.Join(b.homeRoot, ".claude", "skills"), 0o755); err != nil {
		return err
	}
	for _, s := range task.Skills {
		dir := filepath.Join(b.homeRoot, ".claude", "skills", s.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(s.Content), 0o644); err != nil {
			return err
		}
	}

	for _, ev := range b.script {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		onEvent(ev)
	}
	close(b.done)
	return nil
}

func (b *skillsRecorderBackend) WriteApproval(string, backend.ApprovalDecision) {}

func TestE2E_AgentSkills_WrittenToDisk(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	owner, err := h.Auth.Register(ctx, "skills@x", "S", "pwpw1234")
	require.NoError(t, err)
	w, err := h.Workspace.Create(ctx, owner.ID, "WS", "ws-skills")
	require.NoError(t, err)
	tok, _, err := h.Runtime.IssueInstallToken(ctx, w.ID, owner.ID, time.Hour)
	require.NoError(t, err)

	script := []backend.Event{
		{Type: "system", Payload: []byte(`{"session_id":"sess1"}`)},
		{Type: "assistant_text", Payload: []byte(`{"text":"hi"}`)},
	}

	rec := &skillsRecorderBackend{script: script, done: make(chan struct{}, 1)}
	factory := func(bt backend.Task) backend.Backend { return rec }
	_ = h.StartDaemonWithFactory(ctx, "skills-daemon", factory, tok)

	require.Eventually(t, func() bool {
		rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
		return len(rs) == 1 && rs[0].Online
	}, 20*time.Second, 100*time.Millisecond)

	rs, _ := h.Runtime.ListByWorkspace(ctx, w.ID)
	rt := rs[0]

	ag, err := h.Agent.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: rt.ID, Handle: "writer", Name: "W",
		Skills: []service.SkillInput{
			{Name: "smoke", Content: "# Smoke\nhello"},
			{Name: "ship", Description: "ship pull requests", Content: "# Ship"},
		},
	})
	require.NoError(t, err)
	p, err := h.Project.Create(ctx, owner.ID, w.ID, "P", "")
	require.NoError(t, err)
	card, err := h.Task.Create(ctx, owner.ID, p.ID, "T1", "", 0)
	require.NoError(t, err)

	_, runs, err := h.Message.AppendUser(ctx, owner.ID, card.ID, "@writer hi", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)

	require.Eventually(t, func() bool {
		all, _ := h.Run.ListByCard(ctx, card.ID)
		return len(all) > 0 && all[0].Status == "done"
	}, 30*time.Second, 100*time.Millisecond)

	rec.mu.Lock()
	gotSkills := rec.gotSkills
	homeRoot := rec.homeRoot
	rec.mu.Unlock()

	require.Len(t, gotSkills, 2, "backend should receive both skills via snapshot")
	require.Equal(t, "smoke", gotSkills[0].Name)
	require.Equal(t, "# Smoke\nhello", gotSkills[0].Content)

	b1, err := os.ReadFile(filepath.Join(homeRoot, ".claude", "skills", "smoke", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# Smoke\nhello", string(b1))
	b2, err := os.ReadFile(filepath.Join(homeRoot, ".claude", "skills", "ship", "SKILL.md"))
	require.NoError(t, err)
	require.Equal(t, "# Ship", string(b2))
}
