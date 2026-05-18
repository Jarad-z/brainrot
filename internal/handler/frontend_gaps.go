// Package handler — frontend_gaps.go contains read endpoints added in
// response to docs/BACKEND_GAPS.md (frontend coding-agent requests).
// They use the pgx pool directly so this file is decoupled from sqlc
// codegen; bespoke joins (workspace/me approval hubs) sit here too.
package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/handler/middleware"
	"github.com/zhangtema/brainrot/internal/service"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// GapHandler wires read-only endpoints that don't yet have sqlc-generated
// queries. It depends on the raw pool and the workspace service for RBAC.
type GapHandler struct {
	Pool *pgxpool.Pool
	WS   *service.Workspace
}

// ---------- Gap #9: GET /tasks/{task_id}/artifacts ----------

func (h *GapHandler) ListTaskArtifacts(w http.ResponseWriter, r *http.Request) {
	taskID, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.assertTaskMember(r, taskID, caller); err != nil {
		writeAuthErr(w, err)
		return
	}
	rows, err := h.Pool.Query(r.Context(), `
		SELECT id, project_id, task_card_id, task_run_id, filename, mime_type,
		       size_bytes, blob_key, sha256, source, excluded, created_at
		  FROM artifact
		 WHERE task_card_id = $1 AND excluded = false
		 ORDER BY created_at DESC`, taskID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []dbgen.Artifact{}
	for rows.Next() {
		var a dbgen.Artifact
		if err := rows.Scan(&a.ID, &a.ProjectID, &a.TaskCardID, &a.TaskRunID,
			&a.Filename, &a.MimeType, &a.SizeBytes, &a.BlobKey, &a.Sha256,
			&a.Source, &a.Excluded, &a.CreatedAt); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out = append(out, a)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- Gap #11: GET /tasks/{task_id}/approvals ----------

// TaskApprovalItem is ApprovalRequest + the requesting agent's id/handle so
// the hub view and chat re-render don't need an N+1 agent lookup.
type TaskApprovalItem struct {
	dbgen.ApprovalRequest
	AgentID     uuid.UUID `json:"agent_id"`
	AgentHandle string    `json:"agent_handle"`
}

func (h *GapHandler) ListTaskApprovals(w http.ResponseWriter, r *http.Request) {
	taskID, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.assertTaskMember(r, taskID, caller); err != nil {
		writeAuthErr(w, err)
		return
	}
	rows, err := h.Pool.Query(r.Context(), `
		SELECT ar.id, ar.run_id, ar.task_card_id, ar.tool_name, ar.tool_input,
		       ar.status, ar.decided_by, ar.decided_at, ar.decision_note,
		       ar.created_at, ar.expires_at,
		       r.agent_id, ag.handle
		  FROM approval_request ar
		  JOIN agent_task_queue r ON r.id = ar.run_id
		  JOIN agent ag           ON ag.id = r.agent_id
		 WHERE ar.task_card_id = $1
		 ORDER BY ar.created_at DESC`, taskID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []TaskApprovalItem{}
	for rows.Next() {
		var ap TaskApprovalItem
		if err := rows.Scan(&ap.ID, &ap.RunID, &ap.TaskCardID, &ap.ToolName,
			&ap.ToolInput, &ap.Status, &ap.DecidedBy, &ap.DecidedAt,
			&ap.DecisionNote, &ap.CreatedAt, &ap.ExpiresAt,
			&ap.AgentID, &ap.AgentHandle); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		out = append(out, ap)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- Gap #15: GET /workspaces/{ws_id}/approvals?status=... ----------

// ApprovalHubItem mirrors the schema in BACKEND_GAPS.md #15.
type ApprovalHubItem struct {
	dbgen.ApprovalRequest
	ProjectID   uuid.UUID `json:"project_id"`
	ProjectName string    `json:"project_name"`
	TaskID      uuid.UUID `json:"task_id"`
	TaskTitle   string    `json:"task_title"`
	AgentID     uuid.UUID `json:"agent_id"`
	AgentHandle string    `json:"agent_handle"`
}

func (h *GapHandler) ListWorkspaceApprovals(w http.ResponseWriter, r *http.Request) {
	wsID, err := uuid.Parse(chi.URLParam(r, "ws_id"))
	if err != nil {
		http.Error(w, "bad ws_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if _, err := h.WS.RoleFor(r.Context(), wsID, caller); err != nil {
		writeAuthErr(w, service.ErrForbidden)
		return
	}
	status := r.URL.Query().Get("status")
	rows, err := h.Pool.Query(r.Context(), `
		SELECT ar.id, ar.run_id, ar.task_card_id, ar.tool_name, ar.tool_input,
		       ar.status, ar.decided_by, ar.decided_at, ar.decision_note,
		       ar.created_at, ar.expires_at,
		       tc.project_id, tc.title, p.name,
		       r.agent_id, ag.handle
		  FROM approval_request ar
		  JOIN task_card tc        ON tc.id = ar.task_card_id
		  JOIN project p           ON p.id  = tc.project_id
		  JOIN agent_task_queue r  ON r.id  = ar.run_id
		  JOIN agent ag            ON ag.id = r.agent_id
		 WHERE p.workspace_id = $1
		   AND ($2::text = '' OR ar.status = $2::text)
		 ORDER BY ar.created_at DESC`, wsID, status)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []ApprovalHubItem{}
	for rows.Next() {
		var it ApprovalHubItem
		if err := rows.Scan(&it.ID, &it.RunID, &it.TaskCardID, &it.ToolName,
			&it.ToolInput, &it.Status, &it.DecidedBy, &it.DecidedAt,
			&it.DecisionNote, &it.CreatedAt, &it.ExpiresAt,
			&it.ProjectID, &it.TaskTitle, &it.ProjectName,
			&it.AgentID, &it.AgentHandle); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		it.TaskID = it.TaskCardID
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- Gap #14: GET /me/pending-approvals[?count_only=1] ----------

// PendingItem extends ApprovalHubItem with workspace_id for the cross-ws view.
type PendingItem struct {
	ApprovalHubItem
	WorkspaceID uuid.UUID `json:"workspace_id"`
}

func (h *GapHandler) MyPendingApprovals(w http.ResponseWriter, r *http.Request) {
	caller := middleware.MustUserID(r.Context())
	countOnly := r.URL.Query().Get("count_only") == "1"

	if countOnly {
		var n int64
		err := h.Pool.QueryRow(r.Context(), `
			SELECT count(*)
			  FROM approval_request ar
			  JOIN task_card tc        ON tc.id = ar.task_card_id
			  JOIN project p           ON p.id  = tc.project_id
			  JOIN workspace_member m  ON m.workspace_id = p.workspace_id
			 WHERE m.user_id = $1
			   AND ar.status = 'pending'
			   AND ar.expires_at > now()`, caller).Scan(&n)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"count": n})
		return
	}

	rows, err := h.Pool.Query(r.Context(), `
		SELECT ar.id, ar.run_id, ar.task_card_id, ar.tool_name, ar.tool_input,
		       ar.status, ar.decided_by, ar.decided_at, ar.decision_note,
		       ar.created_at, ar.expires_at,
		       tc.project_id, tc.title, p.name,
		       r.agent_id, ag.handle, p.workspace_id
		  FROM approval_request ar
		  JOIN task_card tc        ON tc.id = ar.task_card_id
		  JOIN project p           ON p.id  = tc.project_id
		  JOIN workspace_member m  ON m.workspace_id = p.workspace_id
		  JOIN agent_task_queue r  ON r.id = ar.run_id
		  JOIN agent ag            ON ag.id = r.agent_id
		 WHERE m.user_id = $1
		   AND ar.status = 'pending'
		   AND ar.expires_at > now()
		 ORDER BY ar.created_at DESC`, caller)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items := []PendingItem{}
	for rows.Next() {
		var it PendingItem
		if err := rows.Scan(&it.ID, &it.RunID, &it.TaskCardID, &it.ToolName,
			&it.ToolInput, &it.Status, &it.DecidedBy, &it.DecidedAt,
			&it.DecisionNote, &it.CreatedAt, &it.ExpiresAt,
			&it.ProjectID, &it.TaskTitle, &it.ProjectName,
			&it.AgentID, &it.AgentHandle, &it.WorkspaceID); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		it.TaskID = it.TaskCardID
		items = append(items, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"count": len(items),
		"items": items,
	})
}

// ---------- Gap #8: GET /tasks/{task_id}/messages?before=...&limit=N ----------

// MessagesPage is the cursor-paged response when ?limit is provided.
// next_cursor is the created_at of the oldest returned row, suitable to be
// passed back as `before=` in the next request; "" when there are no more.
type MessagesPage struct {
	Messages   []MessageView `json:"messages"`
	NextCursor string        `json:"next_cursor"`
}

func (h *GapHandler) ListTaskMessagesPaged(w http.ResponseWriter, r *http.Request) {
	taskID, err := uuid.Parse(chi.URLParam(r, "task_id"))
	if err != nil {
		http.Error(w, "bad task_id", http.StatusBadRequest)
		return
	}
	caller := middleware.MustUserID(r.Context())
	if err := h.assertTaskMember(r, taskID, caller); err != nil {
		writeAuthErr(w, err)
		return
	}

	// Legacy compat: no limit or before → full list ascending (existing behavior).
	q := r.URL.Query()
	limStr := q.Get("limit")
	beforeStr := q.Get("before")
	if limStr == "" && beforeStr == "" {
		rows, err := h.Pool.Query(r.Context(), `
			SELECT id, task_card_id, role, author_user_id, author_agent_id,
			       content, task_run_id, seq, metadata, created_at
			  FROM message WHERE task_card_id = $1 ORDER BY created_at`, taskID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		out, err := scanMessages(rows)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, toMessageViews(out))
		return
	}

	limit := 50
	if v, err := parsePositiveInt(limStr); err == nil && v > 0 {
		if v > 500 {
			v = 500
		}
		limit = v
	}
	var before *time.Time
	if beforeStr != "" {
		t, err := time.Parse(time.RFC3339Nano, beforeStr)
		if err != nil {
			http.Error(w, "bad before", http.StatusBadRequest)
			return
		}
		before = &t
	}

	rows, err := h.Pool.Query(r.Context(), `
		SELECT id, task_card_id, role, author_user_id, author_agent_id,
		       content, task_run_id, seq, metadata, created_at
		  FROM message
		 WHERE task_card_id = $1
		   AND ($2::timestamptz IS NULL OR created_at < $2::timestamptz)
		 ORDER BY created_at DESC
		 LIMIT $3`, taskID, before, limit+1)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	desc, err := scanMessages(rows)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	nextCursor := ""
	if len(desc) > limit {
		nextCursor = desc[limit-1].CreatedAt.UTC().Format(time.RFC3339Nano)
		desc = desc[:limit]
	}
	// flip to ascending so the chat renderer can append directly.
	for i, j := 0, len(desc)-1; i < j; i, j = i+1, j-1 {
		desc[i], desc[j] = desc[j], desc[i]
	}
	writeJSON(w, http.StatusOK, MessagesPage{Messages: toMessageViews(desc), NextCursor: nextCursor})
}

// ---------- helpers ----------

func scanMessages(rows pgx.Rows) ([]dbgen.Message, error) {
	out := []dbgen.Message{}
	for rows.Next() {
		var m dbgen.Message
		if err := rows.Scan(&m.ID, &m.TaskCardID, &m.Role, &m.AuthorUserID,
			&m.AuthorAgentID, &m.Content, &m.TaskRunID, &m.Seq, &m.Metadata,
			&m.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func parsePositiveInt(s string) (int, error) {
	if s == "" {
		return 0, errors.New("empty")
	}
	var n int
	if err := json.Unmarshal([]byte(s), &n); err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, errors.New("negative")
	}
	return n, nil
}

// assertTaskMember loads the task → project → workspace chain and ensures the
// caller is at least a viewer. Returns service.ErrForbidden when not a member.
func (h *GapHandler) assertTaskMember(r *http.Request, taskID, caller uuid.UUID) error {
	var wsID uuid.UUID
	err := h.Pool.QueryRow(r.Context(), `
		SELECT p.workspace_id FROM task_card t
		  JOIN project p ON p.id = t.project_id
		 WHERE t.id = $1`, taskID).Scan(&wsID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return service.ErrForbidden
		}
		return err
	}
	if _, err := h.WS.RoleFor(r.Context(), wsID, caller); err != nil {
		return service.ErrForbidden
	}
	return nil
}

func writeAuthErr(w http.ResponseWriter, err error) {
	if errors.Is(err, service.ErrForbidden) || errors.Is(err, service.ErrNotMember) {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	http.Error(w, err.Error(), http.StatusInternalServerError)
}
