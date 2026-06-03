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

// TestBuildCallbackContent_EmptyInputFallbacks covers the empty-input fallback
// branches (TEST-4). These are the branches most likely to fire in production: a
// done run that produced no assistant_text, a failed run whose Error column was
// NULL, and a canceled run with no partial text. The callers initialize LastText
// and ErrText to "" and only fill them conditionally, so each fallback is
// reachable.
func TestBuildCallbackContent_EmptyInputFallbacks(t *testing.T) {
	cases := []struct {
		name    string
		in      callbackInput
		want    []string // substrings that MUST appear
		notWant []string // substrings that must NOT appear
	}{
		{
			name: "done with empty LastText falls back to no-conclusion notice",
			in: callbackInput{
				Status:     "done",
				ChildTitle: "Login polish",
				LastText:   "", // no assistant_text produced
			},
			want:    []string{"已完成", "（该 run 无文字结论）"},
			notWant: []string{"（无错误详情）"},
		},
		{
			name: "failed with empty ErrText falls back to no-error-detail notice",
			in: callbackInput{
				Status:     "failed",
				ChildTitle: "Login polish",
				ErrText:    "", // run.Error was NULL
			},
			want:    []string{"失败", "（无错误详情）"},
			notWant: []string{"（该 run 无文字结论）"},
		},
		{
			name: "canceled with empty LastText emits preamble only",
			in: callbackInput{
				Status:     "canceled",
				ChildTitle: "Login polish",
				LastText:   "", // nothing salvageable
			},
			want:    []string{"被人工中断", "仅供参考"},
			notWant: []string{"（该 run 无文字结论）", "（无错误详情）"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.ChildCardID = uuid.New()
			tc.in.RunID = uuid.New()
			c := buildCallbackContent(tc.in)
			text, _ := c["text"].(string)
			// Header is always line 1; the body follows. Assert against the body so a
			// status appearing in the header (e.g. status=done) does not satisfy a
			// body assertion.
			parts := strings.SplitN(text, "\n\n", 2)
			if len(parts) != 2 {
				t.Fatalf("expected header + body separated by blank line; got %q", text)
			}
			body := parts[1]
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("body missing %q; got %q", want, body)
				}
			}
			for _, notWant := range tc.notWant {
				if strings.Contains(body, notWant) {
					t.Errorf("body unexpectedly contains %q; got %q", notWant, body)
				}
			}
		})
	}
}
