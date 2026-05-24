package handler

import (
	"net/http"

	"github.com/zhangtema/brainrot/internal/service"
)

// InvitationHandler is being rewritten in Task 21 to use service.WorkspaceInvitation.
// The legacy email-based invite (Workspace.InviteByEmail) was removed in Task 17;
// this stub keeps the build green between Commit 1 (Task 17) and Commit 2 (Task 21).
// After Commit 2 this whole file is replaced.
type InvitationHandler struct {
	Svc *service.Workspace
}

// Invite is the legacy entry point. It now returns 410 Gone — the email-based
// invite flow was replaced by the friend-gated WorkspaceInvitation service.
func (h *InvitationHandler) Invite(w http.ResponseWriter, r *http.Request) {
	http.Error(w, "invitation flow superseded by v2 — see Task 21 commit", http.StatusGone)
}
