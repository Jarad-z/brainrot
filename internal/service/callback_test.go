package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestBuildCallbackContent_DoneHeaderAndBody(t *testing.T) {
	child := uuid.New()
	run := uuid.New()
	c := buildCallbackContent(callbackInput{
		Status:      "done",
		ChildCardID: child,
		RunID:       run,
		Depth:       1,
		ChildTitle:  "Login polish",
		LastText:    "Branch polish/login ready; screenshots attached.",
		ErrText:     "",
		DeepLink:    "/w/x/p/y/t/" + child.String(),
	})
	text, _ := c["text"].(string)
	lines := strings.SplitN(text, "\n", 2)
	header := lines[0]
	if !strings.HasPrefix(header, "BRAINROT_CALLBACK v=1 ") {
		t.Fatalf("bad header: %q", header)
	}
	for _, want := range []string{"status=done", "child_card=" + child.String(), "run_id=" + run.String(), "depth=1"} {
		if !strings.Contains(header, want) {
			t.Errorf("header missing %q; got %q", want, header)
		}
	}
	if !strings.Contains(text, "polish/login ready") {
		t.Errorf("body missing last text; got %q", text)
	}
	if c["callback_depth"] != 1 {
		t.Errorf("metadata depth not carried: %v", c["callback_depth"])
	}
}

func TestBuildCallbackContent_FailedUsesError(t *testing.T) {
	c := buildCallbackContent(callbackInput{
		Status:      "failed",
		ChildCardID: uuid.New(),
		RunID:       uuid.New(),
		Depth:       1,
		LastText:    "irrelevant pre-error chatter",
		ErrText:     "tool exited 1: boom",
	})
	text, _ := c["text"].(string)
	if !strings.Contains(text, "tool exited 1: boom") {
		t.Errorf("failed body must surface error; got %q", text)
	}
}

func TestBuildCallbackContent_CanceledDeRatesBody(t *testing.T) {
	c := buildCallbackContent(callbackInput{
		Status:      "canceled",
		ChildCardID: uuid.New(),
		RunID:       uuid.New(),
		Depth:       1,
		LastText:    "half a sen",
	})
	text, _ := c["text"].(string)
	if !strings.Contains(text, "canceled") || !strings.Contains(text, "仅供参考") {
		t.Errorf("canceled body must mark partial; got %q", text)
	}
}
