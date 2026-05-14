//go:build claude_cli

package claude

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

func TestExecute_RealClaudeEmitsAssistantText(t *testing.T) {
	b, err := New()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	saw := false
	err = b.Execute(ctx, t.TempDir(), backend.Task{TriggerText: "Say hi in one word."}, func(e backend.Event) {
		if e.Type == "assistant_text" && strings.Contains(string(e.Payload), "text") {
			saw = true
		}
	})
	require.NoError(t, err)
	require.True(t, saw)
}
