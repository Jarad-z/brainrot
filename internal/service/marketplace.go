package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/events"
	"github.com/zhangtema/brainrot/internal/realtime"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

// Marketplace-scoped error sentinels. Kept in this file (not errors.go) so
// the surface area of one feature stays in one place — matches the friend.go
// / workspace_invitation.go style.
var (
	ErrAgentNotPublic   = errors.New("marketplace: agent not public")
	ErrHandleConflict   = errors.New("marketplace: handle conflict")
	ErrAlreadyInstalled = errors.New("marketplace: agent already installed in workspace")
	ErrInstallNotFound  = errors.New("marketplace: install not found")
)

// Event types for marketplace install/uninstall fanout. Scope is the target
// workspace so other members of that ws see the install row appear live in
// their agent list.
const (
	AgentInstalled   = "agent.installed"
	AgentUninstalled = "agent.uninstalled"
)

// PublicAgentView is the marketplace card / detail shape — minimum disclosure.
// Specifically we do NOT surface instructions, custom_env, custom_args, or
// mcp_config: those are the publisher's IP. Anyone who installs the agent
// only ever calls it via the publisher's runtime, so the runtime sees those
// fields but the installer doesn't need to.
type PublicAgentView struct {
	ID                 uuid.UUID  `json:"id"`
	Handle             string     `json:"handle"`
	Name               string     `json:"name"`
	AvatarURL          *string    `json:"avatar_url,omitempty"`
	Description        string     `json:"description"`
	PublishedAt        *time.Time `json:"published_at,omitempty"`
	InstallCount       int32      `json:"install_count"`
	PublisherID        uuid.UUID  `json:"publisher_id"`
	PublisherName      string     `json:"publisher_name"`
	PublisherAvatarURL *string    `json:"publisher_avatar_url,omitempty"`
}

// InstallView is what an install owner sees in their workspace's install list.
// EffectiveHandle is the handle to use when @-mentioning this install in the
// owning workspace — COALESCE(alias_handle, source.handle).
type InstallView struct {
	ID                uuid.UUID `json:"id"`
	WorkspaceID       uuid.UUID `json:"workspace_id"`
	SourceAgentID     uuid.UUID `json:"source_agent_id"`
	SourceHandle      string    `json:"source_handle"`
	SourceName        string    `json:"source_name"`
	SourceAvatarURL   *string   `json:"source_avatar_url,omitempty"`
	SourceDescription string    `json:"source_description"`
	EffectiveHandle   string    `json:"effective_handle"`
	AliasHandle       *string   `json:"alias_handle,omitempty"`
	PublisherID       uuid.UUID `json:"publisher_id"`
	PublisherName     string    `json:"publisher_name"`
	InstalledAt       time.Time `json:"installed_at"`
}

// Marketplace owns the publish / install lifecycle. It does NOT own creation
// of agents themselves — that stays on the Agent service. Marketplace only
// flips visibility and writes the join table.
type Marketplace struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bus  *events.Bus
	ws   *Workspace
	ag   *Agent
}

func NewMarketplace(pool *pgxpool.Pool, q *dbgen.Queries, bus *events.Bus, ws *Workspace, ag *Agent) *Marketplace {
	return &Marketplace{pool: pool, q: q, bus: bus, ws: ws, ag: ag}
}

// PublishAgent flips an agent from private to public, optionally updating the
// description in the same write. Only the agent's publisher (runtime owner)
// may publish — workspace owners do NOT get an override (matches Agent.Update).
func (s *Marketplace) PublishAgent(ctx context.Context, agentID, callerID uuid.UUID, description *string) error {
	row, err := s.q.GetAgent(ctx, agentID)
	if err != nil {
		return err
	}
	if err := s.ag.requireAgentOwner(ctx, row.RuntimeID, callerID); err != nil {
		return err
	}
	var descArg pgtype.Text
	if description != nil {
		descArg = pgtype.Text{String: *description, Valid: true}
	}
	return s.q.PublishAgent(ctx, dbgen.PublishAgentParams{
		ID: agentID, Description: descArg,
	})
}

// UnpublishAgent flips an agent back to private. Existing installs are NOT
// deleted — they will still resolve via GetInstallByAliasInWorkspace and the
// install rows survive, but the agent no longer appears in search/get-public.
// (Design choice: an unpublish is reversible; revoking installs is destructive.)
func (s *Marketplace) UnpublishAgent(ctx context.Context, agentID, callerID uuid.UUID) error {
	row, err := s.q.GetAgent(ctx, agentID)
	if err != nil {
		return err
	}
	if err := s.ag.requireAgentOwner(ctx, row.RuntimeID, callerID); err != nil {
		return err
	}
	return s.q.UnpublishAgent(ctx, agentID)
}

// SearchPublicAgents returns paginated marketplace cards. Empty query returns
// every public agent ordered by install_count DESC. Anyone logged in can call.
// Limit clamped to [1, 100], default 20.
func (s *Marketplace) SearchPublicAgents(ctx context.Context, query string, limit, offset int) ([]PublicAgentView, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	var q pgtype.Text
	if query = strings.TrimSpace(query); query != "" {
		q = pgtype.Text{String: query, Valid: true}
	}
	rows, err := s.q.SearchPublicAgents(ctx, dbgen.SearchPublicAgentsParams{
		Q: q, Lim: int32(limit), Off: int32(offset),
	})
	if err != nil {
		return nil, err
	}
	out := make([]PublicAgentView, 0, len(rows))
	for _, r := range rows {
		out = append(out, publicViewFromSearchRow(r))
	}
	return out, nil
}

// GetPublicAgent returns the marketplace detail view. Returns ErrAgentNotPublic
// if the agent doesn't exist, is private, or is archived (the query filters all
// three via WHERE visibility='public' AND archived=false).
func (s *Marketplace) GetPublicAgent(ctx context.Context, agentID uuid.UUID) (PublicAgentView, error) {
	r, err := s.q.GetPublicAgent(ctx, agentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PublicAgentView{}, ErrAgentNotPublic
		}
		return PublicAgentView{}, err
	}
	return publicViewFromGetRow(r), nil
}

// InstallAgent records sourceAgentID as installed into targetWsID. Caller must
// be owner/editor of target ws. Source must be public. The effective handle in
// the target ws (alias_handle if provided, else source.handle) must not
// collide with any existing own-agent or other install in the target ws.
func (s *Marketplace) InstallAgent(ctx context.Context, sourceAgentID, targetWsID uuid.UUID, aliasHandle *string, callerID uuid.UUID) error {
	if err := s.ws.requireRole(ctx, targetWsID, callerID, RoleOwner, RoleEditor); err != nil {
		return err
	}
	src, err := s.q.GetPublicAgent(ctx, sourceAgentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAgentNotPublic
		}
		return err
	}
	// Compute the effective handle this install will occupy in the target ws.
	targetHandle := src.Handle
	if aliasHandle != nil && *aliasHandle != "" {
		targetHandle = *aliasHandle
	}
	// Handle-conflict check across own agents and other installs. We do this
	// in the service rather than relying on a DB constraint because installs
	// don't store the effective handle as a column (it's COALESCEd in queries),
	// so there's no single uniqueness target Postgres can enforce for us.
	existing, err := s.q.ListEffectiveHandlesInWorkspace(ctx, targetWsID)
	if err != nil {
		return err
	}
	for _, e := range existing {
		if e.H == targetHandle {
			return ErrHandleConflict
		}
	}
	var aliasArg pgtype.Text
	if aliasHandle != nil && *aliasHandle != "" {
		aliasArg = pgtype.Text{String: *aliasHandle, Valid: true}
	}
	installedBy := callerID
	_, err = s.q.CreateAgentInstall(ctx, dbgen.CreateAgentInstallParams{
		WorkspaceID:   targetWsID,
		SourceAgentID: sourceAgentID,
		AliasHandle:   aliasArg,
		InstalledBy:   &installedBy,
	})
	if err != nil {
		// (workspace_id, source_agent_id) is unique — same agent twice = 23505.
		if isUniqueViolation(err) {
			return ErrAlreadyInstalled
		}
		return err
	}
	s.bus.Publish(events.Event{
		Type: AgentInstalled, Scope: realtime.ScopeWorkspace, ID: targetWsID,
		Payload: map[string]any{
			"source_agent_id":  sourceAgentID,
			"effective_handle": targetHandle,
		},
	})
	return nil
}

// UninstallAgent removes an install row. Caller must be owner/editor of the
// install's workspace (not the publisher's workspace).
func (s *Marketplace) UninstallAgent(ctx context.Context, installID, callerID uuid.UUID) error {
	inv, err := s.q.GetAgentInstall(ctx, installID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInstallNotFound
		}
		return err
	}
	if err := s.ws.requireRole(ctx, inv.WorkspaceID, callerID, RoleOwner, RoleEditor); err != nil {
		return err
	}
	if err := s.q.DeleteAgentInstall(ctx, installID); err != nil {
		return err
	}
	s.bus.Publish(events.Event{
		Type: AgentUninstalled, Scope: realtime.ScopeWorkspace, ID: inv.WorkspaceID,
		Payload: map[string]any{"install_id": installID},
	})
	return nil
}

// ListInstalls returns the install list for a workspace. Any member (any role)
// may view — the install list is part of "what can I @ here?".
func (s *Marketplace) ListInstalls(ctx context.Context, wsID, callerID uuid.UUID) ([]InstallView, error) {
	if err := s.ws.requireRole(ctx, wsID, callerID, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return nil, err
	}
	rows, err := s.q.ListInstallsByWorkspace(ctx, wsID)
	if err != nil {
		return nil, err
	}
	out := make([]InstallView, 0, len(rows))
	for _, r := range rows {
		out = append(out, installViewFromRow(r))
	}
	return out, nil
}

// --- row → view mappers (pgtype.Text → *string conversion happens here) ---

func publicViewFromSearchRow(r dbgen.SearchPublicAgentsRow) PublicAgentView {
	var av, pAv *string
	if r.AvatarUrl.Valid {
		v := r.AvatarUrl.String
		av = &v
	}
	if r.PublisherAvatarUrl.Valid {
		v := r.PublisherAvatarUrl.String
		pAv = &v
	}
	return PublicAgentView{
		ID: r.ID, Handle: r.Handle, Name: r.Name, AvatarURL: av,
		Description: r.Description, PublishedAt: r.PublishedAt,
		InstallCount: r.InstallCount,
		PublisherID:  r.PublisherID, PublisherName: r.PublisherName, PublisherAvatarURL: pAv,
	}
}

func publicViewFromGetRow(r dbgen.GetPublicAgentRow) PublicAgentView {
	var av, pAv *string
	if r.AvatarUrl.Valid {
		v := r.AvatarUrl.String
		av = &v
	}
	if r.PublisherAvatarUrl.Valid {
		v := r.PublisherAvatarUrl.String
		pAv = &v
	}
	return PublicAgentView{
		ID: r.ID, Handle: r.Handle, Name: r.Name, AvatarURL: av,
		Description: r.Description, PublishedAt: r.PublishedAt,
		InstallCount: r.InstallCount,
		PublisherID:  r.PublisherID, PublisherName: r.PublisherName, PublisherAvatarURL: pAv,
	}
}

func installViewFromRow(r dbgen.ListInstallsByWorkspaceRow) InstallView {
	var av, alias *string
	if r.SourceAvatarUrl.Valid {
		v := r.SourceAvatarUrl.String
		av = &v
	}
	eff := r.SourceHandle
	if r.AliasHandle.Valid {
		eff = r.AliasHandle.String
		v := r.AliasHandle.String
		alias = &v
	}
	return InstallView{
		ID: r.ID, WorkspaceID: r.WorkspaceID, SourceAgentID: r.SourceAgentID,
		SourceHandle: r.SourceHandle, SourceName: r.SourceName, SourceAvatarURL: av,
		SourceDescription: r.SourceDescription,
		EffectiveHandle:   eff, AliasHandle: alias,
		PublisherID: r.PublisherID, PublisherName: r.PublisherName,
		InstalledAt: r.InstalledAt,
	}
}
