package service

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// callbackInput is the queryable data assembled server-side for a cross-card
// callback message. Status comes from the run's terminal state; LastText is the
// sub-card agent's last assistant_text (done) or empty otherwise; ErrText is the
// run's error (failed).
type callbackInput struct {
	Status      string // done|failed|canceled
	ChildCardID uuid.UUID
	RunID       uuid.UUID
	Depth       int
	ChildTitle  string
	LastText    string
	ErrText     string
	DeepLink    string
}

// buildCallbackContent returns the JSONB content map for a role='system'
// callback message. The first line is a machine-parseable header (Jeff greps
// it); the rest is human/agent-readable body shaped by status.
func buildCallbackContent(in callbackInput) map[string]any {
	header := fmt.Sprintf(
		"BRAINROT_CALLBACK v=1 status=%s child_card=%s run_id=%s depth=%d",
		in.Status, in.ChildCardID, in.RunID, in.Depth,
	)

	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n\n")
	title := in.ChildTitle
	if title == "" {
		title = in.ChildCardID.String()
	}
	switch in.Status {
	case "done":
		b.WriteString(fmt.Sprintf("子卡「%s」已完成。最终结论：\n", title))
		if in.LastText != "" {
			b.WriteString(in.LastText)
		} else {
			b.WriteString("（该 run 无文字结论）")
		}
	case "failed":
		b.WriteString(fmt.Sprintf("子卡「%s」失败，原因如下：\n", title))
		if in.ErrText != "" {
			b.WriteString(in.ErrText)
		} else {
			b.WriteString("（无错误详情）")
		}
	case "canceled":
		b.WriteString(fmt.Sprintf("子卡「%s」被人工中断（canceled），产出可能只做了一半，下方文本仅供参考，不作为结论：\n", title))
		if in.LastText != "" {
			b.WriteString(in.LastText)
		}
	}
	if in.DeepLink != "" {
		b.WriteString("\n\n查看子卡：")
		b.WriteString(in.DeepLink)
	}

	return map[string]any{
		"text":           b.String(),
		"callback":       true,
		"callback_depth": in.Depth,
		"child_card_id":  in.ChildCardID.String(),
		"run_id":         in.RunID.String(),
		"status":         in.Status,
	}
}
