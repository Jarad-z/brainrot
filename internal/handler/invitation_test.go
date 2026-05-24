//go:build integration

package handler_test

import (
	"testing"
)

// TestInvitations_InviteAndUnknown was an integration test for the legacy
// email-based InvitationHandler.Invite (removed in Task 17 / Task 21).
//
// The handler was rewritten in Task 21 to use service.WorkspaceInvitation
// with a new body shape ({invitee_user_id, role}) and a friend-gated flow.
// New integration tests for the v2 handler should be added as a follow-up,
// modeled after member_test.go (see the friend-system plan, Tasks 18-20).
func TestInvitations_InviteAndUnknown(t *testing.T) {
	t.Skip("legacy InviteByEmail handler test — rewrite against new v2 flow as a follow-up")
}
