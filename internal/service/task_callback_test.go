//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/service"
	"github.com/zhangtema/brainrot/internal/testdb"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

func TestTask_SetAutoCallbackAndManualCallback(t *testing.T) {
	pool := testdb.Start(t)
	q := dbgen.New(pool)
	authS := service.NewAuth(pool, q)
	wsS := service.NewWorkspace(pool, q)
	rtS := service.NewRuntime(pool, q)
	agS := service.NewAgent(pool, q, wsS)
	pjS := service.NewProject(pool, q, wsS)
	tkS := service.NewTask(pool, q, wsS, pjS)
	msgS := service.NewMessage(pool, q, wsS, agS)
	runS := service.NewRun(pool, q)
	ctx := context.Background()

	owner, _ := authS.Register(ctx, "o@m", "O", "pwpw1234")
	w, _ := wsS.Create(ctx, owner.ID, "W", "wm")
	tok, _, _ := rtS.IssueInstallToken(ctx, w.ID, owner.ID, time.Minute)
	r, _, _ := rtS.Register(ctx, tok, "h", "linux", "amd64", "M")
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W"})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	main, _ := q.GetMainCardByProject(ctx, p.ID)
	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)

	// SetAutoCallback toggles the flag.
	require.NoError(t, tkS.SetAutoCallback(ctx, owner.ID, sub.ID, true))
	got, _ := tkS.Get(ctx, owner.ID, sub.ID)
	require.True(t, got.AutoCallback)

	// Give the sub-card a completed run with a final message stored in the REAL
	// two-level daemon wire shape ({type, payload-stringified-json}). The earlier
	// fixture used a top-level "text" the daemon never emits, masking CB-1.
	const agentText = "done ok"
	_, runs, _ := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.Len(t, runs, 1)
	_, _ = runS.AppendAgentMessage(ctx, r.ID, runs[0].RunID, 1, map[string]any{
		"type":    "assistant_text",
		"payload": `{"text":"` + agentText + `"}`,
	})
	require.NoError(t, runS.Complete(ctx, r.ID, runs[0].RunID, "done", "", ""))

	// Manual callback posts a BRAINROT_CALLBACK system message to the main card.
	require.NoError(t, tkS.FireManualCallback(ctx, owner.ID, sub.ID))
	msgs, _ := q.ListMessagesByCard(ctx, main.ID)
	count := 0
	manualBodyHasText := false
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(string(m.Content), "BRAINROT_CALLBACK") {
			count++
			// CB-1: the manual callback body must carry the agent's actual last
			// assistant_text (decoded from the two-level wire shape via SQL), not
			// the （该 run 无文字结论）fallback.
			var c struct {
				Text string `json:"text"`
			}
			require.NoError(t, json.Unmarshal(m.Content, &c))
			if strings.Contains(c.Text, agentText) {
				manualBodyHasText = true
				require.NotContains(t, c.Text, "该 run 无文字结论",
					"callback body must not fall back to the no-text notice")
			}
		}
	}
	// One from the auto-callback on Complete (sub had auto_callback=true) + one from
	// manual = exactly 2. Pinning the exact count (TEST-3) means a no-op
	// FireManualCallback would fail this test, instead of being masked by >= 1.
	require.Equal(t, 2, count, "expected exactly two callback messages on main card (auto + manual)")
	require.True(t, manualBodyHasText,
		"a callback body must positively contain the agent's last assistant_text (CB-1)")
}
