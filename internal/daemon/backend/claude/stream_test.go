package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

func readLines(t *testing.T, name string) [][]byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	var lines [][]byte
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<16), 16<<20)
	for sc.Scan() {
		lines = append(lines, append([]byte{}, sc.Bytes()...))
	}
	return lines
}

func TestParseLine_System_ExtractsSessionID(t *testing.T) {
	ev, sess, err := parseClaudeStreamLine(readLines(t, "system.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "system", ev.Type)
	require.Equal(t, "sess_abc123", sess)
}

func TestParseLine_AssistantText(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "assistant_text.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "assistant_text", ev.Type)
	var p struct {
		Text string `json:"text"`
	}
	require.NoError(t, json.Unmarshal(ev.Payload, &p))
	require.Equal(t, "hello world", p.Text)
}

func TestParseLine_ToolUse(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "tool_use.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "tool_use", ev.Type)
}

func TestParseLine_ToolResult(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "tool_result.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "tool_result", ev.Type)
}

func TestParseLine_PermissionRequest(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "permission_request.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "permission_request", ev.Type)
	var p struct {
		ToolName  string         `json:"tool_name"`
		Input     map[string]any `json:"input"`
		ToolUseID string         `json:"tool_use_id"`
	}
	require.NoError(t, json.Unmarshal(ev.Payload, &p))
	require.Equal(t, "Bash", p.ToolName)
	require.Equal(t, "tu_2", p.ToolUseID)
}

func TestParseLine_Thinking(t *testing.T) {
	ev, _, err := parseClaudeStreamLine(readLines(t, "thinking.jsonl")[0])
	require.NoError(t, err)
	require.Equal(t, "thinking", ev.Type)
}

func TestParseLine_MalformedReturnsError(t *testing.T) {
	_, _, err := parseClaudeStreamLine([]byte("not json"))
	require.Error(t, err)
}

func TestParseLine_UnknownTypePassesThroughAsRaw(t *testing.T) {
	ev, _, err := parseClaudeStreamLine([]byte(`{"type":"weird","x":1}`))
	require.NoError(t, err)
	require.Equal(t, "weird", ev.Type)
}

var _ = backend.Event{}
