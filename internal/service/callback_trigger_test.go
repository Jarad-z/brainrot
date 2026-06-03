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

func TestRunComplete_AutoCallbackPostsSystemMessageToMainCard(t *testing.T) {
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
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	main, err := q.GetMainCardByProject(ctx, p.ID)
	require.NoError(t, err)

	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)
	require.NoError(t, q.SetTaskAutoCallback(ctx, dbgen.SetTaskAutoCallbackParams{ID: sub.ID, AutoCallback: true}))

	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	runID := runs[0].RunID
	// Store the agent's final text in the REAL two-level daemon wire shape
	// (runner.go:112-115): {"type": ev.Type, "payload": <stringified-json>}, where
	// an assistant_text payload is itself a JSON string {"text":"..."}. The earlier
	// fixture passed a top-level "text" the daemon never sends, which masked CB-1:
	// the body silently fell into the （该 run 无文字结论）fallback.
	const agentText = "all done, branch ready"
	_, err = runS.AppendAgentMessage(ctx, r.ID, runID, 1, map[string]any{
		"type":    "assistant_text",
		"payload": `{"text":"` + agentText + `"}`,
	})
	require.NoError(t, err)

	require.NoError(t, runS.Complete(ctx, r.ID, runID, "done", "", ""))

	msgs, err := q.ListMessagesByCard(ctx, main.ID)
	require.NoError(t, err)
	var cbBody string
	for _, m := range msgs {
		if m.Role == "system" && strings.Contains(string(m.Content), "BRAINROT_CALLBACK") {
			cbBody = decodeCallbackText(t, m.Content)
		}
	}
	require.NotEmpty(t, cbBody, "expected a BRAINROT_CALLBACK system message on the main card")
	// CB-1: the callback body must positively carry the agent's actual last
	// assistant_text and must NOT degrade to the empty-conclusion fallback.
	require.Contains(t, cbBody, agentText,
		"done-status callback body must contain the agent's last assistant_text")
	require.NotContains(t, cbBody, "该 run 无文字结论",
		"callback must not fall back to the no-text notice when assistant_text exists")
}

// decodeCallbackText extracts the human/agent-readable body of a callback system
// message. The message content is a JSONB object whose "text" field holds the
// rendered callback body (see buildCallbackContent).
func decodeCallbackText(t *testing.T, content []byte) string {
	t.Helper()
	var c struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(content, &c))
	return c.Text
}

// TestGetLastAssistantTextForRun_ResultTerminatedRun proves CB-2: when a run's
// final (highest-seq) daemon event is a `result` frame, the query must still
// return the agent's last assistant_text, not the trailing frame. Fixtures use
// the REAL two-level wire shape the daemon stores (runner.go:112-115):
// {"type": ev.Type, "payload": <stringified-json>}, where an assistant_text
// payload is itself a JSON string `{"text":"..."}`. The pre-CB-2 query (no type
// filter, ORDER BY seq DESC) returned the seq=2 `result` row instead.
func TestGetLastAssistantTextForRun_ResultTerminatedRun(t *testing.T) {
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
	ag, _ := agS.Create(ctx, owner.ID, service.AgentInput{
		WorkspaceID: w.ID, RuntimeID: r.ID, Handle: "worker", Name: "W",
	})
	p, _ := pjS.Create(ctx, owner.ID, w.ID, "P", "")
	sub, _ := tkS.Create(ctx, owner.ID, p.ID, "Sub", "", 0)

	_, runs, err := msgS.AppendUser(ctx, owner.ID, sub.ID, "@worker go", []string{ag.ID.String()})
	require.NoError(t, err)
	require.Len(t, runs, 1)
	runID := runs[0].RunID

	// seq=1: the assistant's real text, stored in the two-level wire shape.
	_, err = runS.AppendAgentMessage(ctx, r.ID, runID, 1, map[string]any{
		"type":    "assistant_text",
		"payload": `{"text":"all done, branch ready"}`,
	})
	require.NoError(t, err)
	// seq=2: a trailing `result` frame — the highest-seq agent row. The old query
	// would return THIS row (and decode no text).
	_, err = runS.AppendAgentMessage(ctx, r.ID, runID, 2, map[string]any{
		"type":    "result",
		"payload": `{"subtype":"success","is_error":false}`,
	})
	require.NoError(t, err)

	got, err := q.GetLastAssistantTextForRun(ctx, &runID)
	require.NoError(t, err)
	require.Equal(t, "all done, branch ready", got,
		"must return the last assistant_text, not the trailing result frame")
}
