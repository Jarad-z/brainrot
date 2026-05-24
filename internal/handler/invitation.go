package handler

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
)

// InvitationHandler exposes the workspace invitation flow defined by
// service.WorkspaceInvitation (friend-gated, pending-row, accept-required).
// Replaces the legacy email-based Invite handler removed in Task 17.
type InvitationHandler struct {
	Svc *service.WorkspaceInvitation
}

type createInvitationReq struct {
	InviteeUserID uuid.UUID `json:"invitee_user_id"`
	Role          string    `json:"role"`
}

// invitationDecideReq is the body for accepting or declining an invitation.
// Note: a `decideReq` type already exists in approval.go with a different
// shape ({decision, note}) — keep this type local to invitations.
type invitationDecideReq struct {
	Action string `json:"action"` // "accept" | "decline"
}

// Create handles POST /workspaces/{ws_id}/invitations.
// Body: {invitee_user_id, role}. Caller must be a workspace owner AND
// already friends with the invitee.
func (h *InvitationHandler) Create(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	var req createInvitationReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	err = h.Svc.CreateInvitation(r.Context(), wsID, caller, req.InviteeUserID, req.Role)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, service.ErrForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, service.ErrNotFriends):
		http.Error(w, "not_friends", http.StatusForbidden)
	case errors.Is(err, service.ErrInviteeBlockedInviter):
		http.Error(w, "invitee_blocked_inviter", http.StatusConflict)
	case errors.Is(err, service.ErrInviteeAlreadyMember):
		http.Error(w, "already_member", http.StatusConflict)
	case errors.Is(err, service.ErrRequestExists):
		http.Error(w, "invitation_exists", http.StatusConflict)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

// ListForWorkspace handles GET /workspaces/{ws_id}/invitations.
// Owner-only: returns pending invitations for this workspace.
func (h *InvitationHandler) ListForWorkspace(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListWorkspaceInvitations(r.Context(), wsID, caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// Revoke handles DELETE /workspaces/{ws_id}/invitations/{inv_id}.
// Owner-only.
func (h *InvitationHandler) Revoke(w http.ResponseWriter, r *http.Request) {
	invID, err := uuid.Parse(chi.URLParam(r, "inv_id"))
	if err != nil {
		http.Error(w, "bad inv_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.Svc.RevokeInvitation(r.Context(), invID, caller); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListIncoming handles GET /invitations.
// Returns the caller's incoming pending invitations.
func (h *InvitationHandler) ListIncoming(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	list, err := h.Svc.ListIncomingInvitations(r.Context(), caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// Decide handles PATCH /invitations/{inv_id}.
// Body: {action: "accept"|"decline"}. Caller must be the invitee.
func (h *InvitationHandler) Decide(w http.ResponseWriter, r *http.Request) {
	invID, err := uuid.Parse(chi.URLParam(r, "inv_id"))
	if err != nil {
		http.Error(w, "bad inv_id", http.StatusBadRequest)
		return
	}
	var req invitationDecideReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	switch req.Action {
	case "accept":
		if err := h.Svc.AcceptInvitation(r.Context(), invID, caller); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	case "decline":
		if err := h.Svc.DeclineInvitation(r.Context(), invID, caller); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "bad action", http.StatusBadRequest)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
