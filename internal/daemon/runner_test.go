package daemon

import (
	"reflect"
	"testing"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
	"github.com/zhangtema/brainrot/pkg/protocol"
)

func TestToBackendHistory(t *testing.T) {
	in := []protocol.HistoryMessage{
		{Role: "user", Author: "alice", Content: "hi"},
		{Role: "agent", Author: "bot", Content: "hello"},
	}
	got := toBackendHistory(in)
	want := []backend.HistoryMessage{
		{Role: "user", Content: "hi"},
		{Role: "agent", Content: "hello"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("toBackendHistory mismatch:\n got=%#v\nwant=%#v", got, want)
	}
}

func TestToBackendHistory_Nil(t *testing.T) {
	if got := toBackendHistory(nil); got != nil {
		t.Fatalf("nil in should produce nil out, got %v", got)
	}
}

func TestToBackendHistory_Empty(t *testing.T) {
	got := toBackendHistory([]protocol.HistoryMessage{})
	if len(got) != 0 {
		t.Fatalf("empty in should produce empty/nil out, got %v", got)
	}
}
