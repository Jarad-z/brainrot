package daemonws

import "github.com/google/uuid"

// Notifier wraps Hub.Send into named per-purpose helpers. The transport-
// level Hub doesn't know what messages mean; Notifier centralizes the
// "wakeup" / "cancel" / "approval-decided" message shapes so emitters
// (services, handlers) call them by intent rather than by JSON shape.
type Notifier struct{ Hub *Hub }

// Wakeup tells the daemon "you have new pending work; poll the queue."
func (n Notifier) Wakeup(runtimeID uuid.UUID) {
	n.Hub.Send(runtimeID, map[string]any{"type": "task_available", "runtime_id": runtimeID})
}

// CancelRun tells the daemon "abort this in-flight run."
func (n Notifier) CancelRun(runtimeID, runID uuid.UUID) {
	n.Hub.Send(runtimeID, map[string]any{"type": "task_cancel", "run_id": runID})
}

// ApprovalDecided tells the daemon the human has answered a tool approval.
func (n Notifier) ApprovalDecided(runtimeID, runID, approvalID uuid.UUID, decision, note string) {
	n.Hub.Send(runtimeID, map[string]any{
		"type":        "approval_decided",
		"run_id":      runID,
		"approval_id": approvalID,
		"decision":    decision,
		"note":        note,
	})
}
