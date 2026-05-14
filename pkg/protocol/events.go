package protocol

// daemonws.Notifier message types (mirror const, for daemon-side string compare).
const (
	WSTypeTaskAvailable   = "task_available"
	WSTypeTaskCancel      = "task_cancel"
	WSTypeApprovalDecided = "approval_decided"
)
