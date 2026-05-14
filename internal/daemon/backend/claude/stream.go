package claude

import (
	"encoding/json"
	"errors"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

// parseClaudeStreamLine inspects one line of claude --output-format stream-json output.
// Returns the normalized Event, an optional session_id (set only on system init lines), or an error.
func parseClaudeStreamLine(line []byte) (backend.Event, string, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(line, &raw); err != nil {
		return backend.Event{}, "", errors.New("claude: line is not JSON")
	}
	var typ string
	if t, ok := raw["type"]; ok {
		_ = json.Unmarshal(t, &typ)
	}
	switch typ {
	case "system":
		var sys struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(line, &sys)
		return backend.Event{Type: "system", Payload: append([]byte(nil), line...)}, sys.SessionID, nil

	case "assistant":
		return classifyAssistant(line), "", nil

	case "user":
		return classifyUser(line), "", nil

	case "permission_request":
		return backend.Event{Type: "permission_request", Payload: append([]byte(nil), line...)}, "", nil

	default:
		return backend.Event{Type: typ, Payload: append([]byte(nil), line...)}, "", nil
	}
}

func classifyAssistant(line []byte) backend.Event {
	var msg struct {
		Message struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text,omitempty"`
			} `json:"content"`
		} `json:"message"`
	}
	_ = json.Unmarshal(line, &msg)
	if len(msg.Message.Content) == 0 {
		return backend.Event{Type: "assistant", Payload: append([]byte(nil), line...)}
	}
	switch msg.Message.Content[0].Type {
	case "text":
		p, _ := json.Marshal(map[string]any{"text": msg.Message.Content[0].Text})
		return backend.Event{Type: "assistant_text", Payload: p}
	case "tool_use":
		return backend.Event{Type: "tool_use", Payload: append([]byte(nil), line...)}
	case "thinking":
		return backend.Event{Type: "thinking", Payload: append([]byte(nil), line...)}
	default:
		return backend.Event{Type: "assistant", Payload: append([]byte(nil), line...)}
	}
}

func classifyUser(line []byte) backend.Event {
	var msg struct {
		Message struct {
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		} `json:"message"`
	}
	_ = json.Unmarshal(line, &msg)
	if len(msg.Message.Content) > 0 && msg.Message.Content[0].Type == "tool_result" {
		return backend.Event{Type: "tool_result", Payload: append([]byte(nil), line...)}
	}
	return backend.Event{Type: "user", Payload: append([]byte(nil), line...)}
}
