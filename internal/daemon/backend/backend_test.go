package backend

import (
	"testing"
)

func TestTaskHasAgentID(t *testing.T) {
	task := Task{AgentID: "11111111-2222-3333-4444-555555555555"}
	if task.AgentID == "" {
		t.Fatal("expected AgentID to be set")
	}
}
