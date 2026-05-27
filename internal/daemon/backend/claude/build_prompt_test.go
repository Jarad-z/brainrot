package claude

import (
	"strings"
	"testing"

	"github.com/zhangtema/brainrot/internal/daemon/backend"
)

func TestBuildPrompt_OmitsHistoryWhenResuming(t *testing.T) {
	task := backend.Task{
		SessionID:    "sess_abc",
		Instructions: "be helpful",
		History: []backend.HistoryMessage{
			{Role: "user", Content: "earlier turn"},
		},
		TriggerText: "new request",
	}
	got := buildPrompt(task, true)
	if strings.Contains(got, "Recent history") {
		t.Fatalf("history block must be omitted when resuming; got:\n%s", got)
	}
	if strings.Contains(got, "earlier turn") {
		t.Fatalf("history content must not appear when resuming; got:\n%s", got)
	}
	if !strings.Contains(got, "be helpful") {
		t.Fatalf("instructions must still appear; got:\n%s", got)
	}
	if !strings.Contains(got, "new request") {
		t.Fatalf("trigger text must still appear; got:\n%s", got)
	}
}

func TestBuildPrompt_IncludesHistoryWhenFreshSession(t *testing.T) {
	task := backend.Task{
		SessionID: "",
		History: []backend.HistoryMessage{
			{Role: "user", Content: "first message"},
		},
		TriggerText: "now",
	}
	got := buildPrompt(task, false)
	if !strings.Contains(got, "Recent history") {
		t.Fatalf("history block must appear on fresh session; got:\n%s", got)
	}
	if !strings.Contains(got, "first message") {
		t.Fatalf("history content must appear on fresh session; got:\n%s", got)
	}
}
