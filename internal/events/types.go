package events

import "github.com/google/uuid"

// Event is the in-process pub/sub message type. Scope+ID together identify
// which "room" subscribers care about (workspace/project/task). Payload is
// arbitrary JSON-marshalable data; downstream serializers (browser WS,
// HTTP SSE) handle wire encoding.
type Event struct {
	Type    string         `json:"type"`
	Scope   string         `json:"scope"`
	ID      uuid.UUID      `json:"id"`
	Payload map[string]any `json:"payload"`
}

// Type constants are centralized for grep-ability and to keep handler code
// from drifting from emitter code.
const (
	TaskCreated       = "task.created"
	TaskUpdated       = "task.updated"
	MessageAppended   = "message.appended"
	RunCompleted      = "run.completed"
	TaskCallback      = "task.callback"
	AssetAdded        = "asset.added"
	AssetDeleted      = "asset.deleted"
	ArtifactAdded     = "artifact.added"
	ApprovalRequested = "approval.requested"
	ApprovalDecided   = "approval.decided"
	RuntimeOnline     = "runtime.online"
	RuntimeOffline    = "runtime.offline"
)

const (
	FriendRequestSent     = "friend.request.sent"
	FriendRequestAccepted = "friend.request.accepted"
	FriendRequestDeclined = "friend.request.declined"
	FriendRemoved         = "friend.removed"

	WorkspaceInvitationCreated  = "workspace.invitation.created"
	WorkspaceInvitationAccepted = "workspace.invitation.accepted"
	WorkspaceInvitationDeclined = "workspace.invitation.declined"
	WorkspaceInvitationRevoked  = "workspace.invitation.revoked"

	DirectMessageSent = "dm.sent"
	ConversationRead  = "dm.read"
)
