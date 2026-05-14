package protocol

import "encoding/json"

// WSMessage is the generic envelope on daemon WS channel.
type WSMessage struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}
