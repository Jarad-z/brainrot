package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/blob"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

var (
	ErrPluginNotFound         = errors.New("plugin: not found")
	ErrPluginNameConflict     = errors.New("plugin: name already used in this workspace")
	ErrPluginVersionConflict  = errors.New("plugin: version already exists")
	ErrPluginNotPublished     = errors.New("plugin: not published")
	ErrPluginInstallNotFound  = errors.New("plugin: install not found")
	ErrPluginAlreadyInstalled = errors.New("plugin: already installed in workspace")
	ErrPluginNotInWorkspace   = errors.New("plugin: not installed in this workspace")
	ErrPluginAttachConflict   = errors.New("plugin: agent and install must be in the same workspace")
)

const pluginBlobMime = "application/zip"

// PluginService encapsulates plugin lifecycle: author-side (create, push
// version, publish/unpublish) and consumer-side (install, attach to agent).
// Backed by the four migrations 000014: plugin / plugin_version /
// plugin_install / agent_plugin.
type PluginService struct {
	pool  *pgxpool.Pool
	q     *dbgen.Queries
	blobs blob.BlobStore
	ws    *Workspace
}

func NewPluginService(pool *pgxpool.Pool, q *dbgen.Queries, blobs blob.BlobStore, ws *Workspace) *PluginService {
	return &PluginService{pool: pool, q: q, blobs: blobs, ws: ws}
}

// PoolForTest exposes the underlying pool to integration tests that need
// to run raw queries (e.g. ListEffectivePluginsForAgent to verify the
// dispatch payload the runtime would emit). Test-only — production code
// in this repo should not call this.
func (s *PluginService) PoolForTest() *pgxpool.Pool { return s.pool }

// PluginView is the public, snake_case JSON shape returned to clients.
type PluginView struct {
	ID               uuid.UUID  `json:"id"`
	OwnerWorkspaceID uuid.UUID  `json:"owner_workspace_id"`
	Name             string     `json:"name"`
	Description      string     `json:"description"`
	LatestVersionID  *uuid.UUID `json:"latest_version_id,omitempty"`
	LatestVersion    string     `json:"latest_version,omitempty"`
	Visibility       string     `json:"visibility"`
	PublishedAt      *time.Time `json:"published_at,omitempty"`
	Archived         bool       `json:"archived"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

// PluginVersionView is the version-row projection. Manifest is exposed
// raw — clients that just want the parsed plugin.json can use it directly.
type PluginVersionView struct {
	ID             uuid.UUID `json:"id"`
	PluginID       uuid.UUID `json:"plugin_id"`
	Version        string    `json:"version"`
	Manifest       any       `json:"manifest"`
	ChecksumSHA256 string    `json:"checksum_sha256"`
	CreatedAt      time.Time `json:"created_at"`
}

// PluginInstallView is what list-installs returns. Includes the upstream
// plugin's name/description so the UI doesn't have to do an N+1.
type PluginInstallView struct {
	ID                uuid.UUID  `json:"id"`
	WorkspaceID       uuid.UUID  `json:"workspace_id"`
	SourcePluginID    uuid.UUID  `json:"source_plugin_id"`
	PinnedVersionID   *uuid.UUID `json:"pinned_version_id,omitempty"`
	InstalledBy       *uuid.UUID `json:"installed_by,omitempty"`
	InstalledAt       time.Time  `json:"installed_at"`
	PluginName        string     `json:"plugin_name"`
	PluginDescription string     `json:"plugin_description"`
}

// AgentPluginView is one row of "this agent has this plugin attached".
type AgentPluginView struct {
	AgentID         uuid.UUID  `json:"agent_id"`
	PluginInstallID uuid.UUID  `json:"plugin_install_id"`
	SourcePluginID  uuid.UUID  `json:"source_plugin_id"`
	PinnedVersionID *uuid.UUID `json:"pinned_version_id,omitempty"`
	PluginName      string     `json:"plugin_name"`
	Description     string     `json:"plugin_description"`
	Enabled         bool       `json:"enabled"`
	AttachedAt      time.Time  `json:"attached_at"`
}

// PushPluginVersion uploads a new plugin version. Three cases:
//  1. No existing plugin with that name in ws → create plugin + first version.
//  2. Plugin exists, version exists → conflict.
//  3. Plugin exists, version new → append version, update latest_version_id.
//
// Caller must have already validated the zip via plugin_pack.ValidatePluginZip
// and pass the resulting PluginPack alongside the raw zip bytes (we re-read
// the bytes into blob store; pack.Manifest is the source of truth for name/
// version/description).
func (s *PluginService) PushPluginVersion(
	ctx context.Context,
	wsID, callerID uuid.UUID,
	pack *PluginPack,
	zipReader io.Reader,
) (PluginView, PluginVersionView, error) {
	if err := s.ws.requireRole(ctx, wsID, callerID, RoleOwner, RoleEditor); err != nil {
		return PluginView{}, PluginVersionView{}, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PluginView{}, PluginVersionView{}, err
	}
	defer tx.Rollback(ctx)
	qtx := s.q.WithTx(tx)

	// Find or create the plugin row.
	pluginRow, err := qtx.GetPluginByOwnerAndName(ctx, dbgen.GetPluginByOwnerAndNameParams{
		OwnerWorkspaceID: wsID,
		Name:             pack.Manifest.Name,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			pluginRow, err = qtx.CreatePlugin(ctx, dbgen.CreatePluginParams{
				OwnerWorkspaceID: wsID,
				Name:             pack.Manifest.Name,
				Description:      pack.Manifest.Description,
			})
			if err != nil {
				if isUniqueViolation(err) {
					return PluginView{}, PluginVersionView{}, ErrPluginNameConflict
				}
				return PluginView{}, PluginVersionView{}, err
			}
		} else {
			return PluginView{}, PluginVersionView{}, err
		}
	}

	// Persist zip to blob store first (so we have blob_id before INSERT).
	blobKey, err := s.blobs.Put(ctx, pluginRow.Name+"-"+pack.Manifest.Version+".zip", pluginBlobMime, zipReader)
	if err != nil {
		return PluginView{}, PluginVersionView{}, fmt.Errorf("blob put: %w", err)
	}
	blobID, err := uuid.Parse(blobKey)
	if err != nil {
		// Most blob backends return uuid; if they don't we still need to fit
		// the column type. Fail loudly so we know to extend the store.
		return PluginView{}, PluginVersionView{}, fmt.Errorf("blob key %q is not a uuid (extend blob store contract): %w", blobKey, err)
	}

	ver, err := qtx.CreatePluginVersion(ctx, dbgen.CreatePluginVersionParams{
		PluginID:       pluginRow.ID,
		Version:        pack.Manifest.Version,
		Manifest:       pack.Manifest.Raw,
		BlobID:         blobID,
		ChecksumSha256: pack.ChecksumSHA256,
	})
	if err != nil {
		if isUniqueViolation(err) {
			_ = s.blobs.Delete(ctx, blobKey)
			return PluginView{}, PluginVersionView{}, ErrPluginVersionConflict
		}
		_ = s.blobs.Delete(ctx, blobKey)
		return PluginView{}, PluginVersionView{}, err
	}

	if err := qtx.UpdatePluginLatestVersion(ctx, dbgen.UpdatePluginLatestVersionParams{
		ID:              pluginRow.ID,
		LatestVersionID: &ver.ID,
	}); err != nil {
		return PluginView{}, PluginVersionView{}, err
	}

	// Sync description from manifest if changed.
	if pack.Manifest.Description != "" && pack.Manifest.Description != pluginRow.Description {
		pluginRow, err = qtx.UpdatePluginDescription(ctx, dbgen.UpdatePluginDescriptionParams{
			ID:          pluginRow.ID,
			Description: pack.Manifest.Description,
		})
		if err != nil {
			return PluginView{}, PluginVersionView{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return PluginView{}, PluginVersionView{}, err
	}

	pluginRow.LatestVersionID = &ver.ID
	return pluginRowToView(pluginRow, ver.Version), pluginVersionRowToView(ver), nil
}

func (s *PluginService) ListPluginsByOwner(ctx context.Context, wsID, caller uuid.UUID) ([]PluginView, error) {
	if _, err := s.ws.RoleFor(ctx, wsID, caller); err != nil {
		return nil, ErrForbidden
	}
	rows, err := s.q.ListPluginsByOwner(ctx, wsID)
	if err != nil {
		return nil, err
	}
	out := make([]PluginView, len(rows))
	for i, r := range rows {
		out[i] = pluginRowToView(r, "")
	}
	return out, nil
}

func (s *PluginService) GetPlugin(ctx context.Context, id, caller uuid.UUID) (PluginView, error) {
	p, err := s.q.GetPlugin(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PluginView{}, ErrPluginNotFound
		}
		return PluginView{}, err
	}
	// Visibility: anyone in the owner ws can see; public plugins visible to all.
	if p.Visibility != "public" {
		if _, err := s.ws.RoleFor(ctx, p.OwnerWorkspaceID, caller); err != nil {
			return PluginView{}, ErrForbidden
		}
	}
	latestVer := ""
	if p.LatestVersionID != nil {
		if v, err := s.q.GetPluginVersion(ctx, *p.LatestVersionID); err == nil {
			latestVer = v.Version
		}
	}
	return pluginRowToView(p, latestVer), nil
}

func (s *PluginService) ListPluginVersions(ctx context.Context, id, caller uuid.UUID) ([]PluginVersionView, error) {
	p, err := s.q.GetPlugin(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrPluginNotFound
		}
		return nil, err
	}
	if p.Visibility != "public" {
		if _, err := s.ws.RoleFor(ctx, p.OwnerWorkspaceID, caller); err != nil {
			return nil, ErrForbidden
		}
	}
	rows, err := s.q.ListPluginVersions(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]PluginVersionView, len(rows))
	for i, r := range rows {
		out[i] = pluginVersionRowToView(r)
	}
	return out, nil
}

// GetPluginVersionBlob returns the zip bytes of a plugin version for a
// session-authenticated user. Visibility is enforced indirectly: callers
// hit this through /plugins/{id}/versions/{ver}/download which requires
// session/PAT auth, and the auth was already established. We do not
// re-check workspace membership here — plugin content is integrity-checked
// (sha256) but not secret.
func (s *PluginService) GetPluginVersionBlob(ctx context.Context, verID uuid.UUID) (io.ReadCloser, string, error) {
	v, err := s.q.GetPluginVersion(ctx, verID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", ErrPluginNotFound
		}
		return nil, "", err
	}
	rc, err := s.blobs.Get(ctx, v.BlobID.String())
	if err != nil {
		return nil, "", err
	}
	return rc, v.ChecksumSha256, nil
}

// GetPluginVersionBlobForRuntime is the daemon-only path. Returns the zip
// ONLY if the daemon's workspace has the plugin installed. Closes the
// cross-workspace blob-leak hole identified in code review: previously any
// daemon could request any version_id and the server would happily serve
// the zip of a private plugin from another workspace.
func (s *PluginService) GetPluginVersionBlobForRuntime(ctx context.Context, verID, runtimeID uuid.UUID) (io.ReadCloser, string, error) {
	v, err := s.q.GetPluginVersionForRuntime(ctx, dbgen.GetPluginVersionForRuntimeParams{
		ID:   verID,
		ID_2: runtimeID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// Either the version doesn't exist OR the runtime's workspace
			// has no install for this plugin. Don't distinguish; both
			// look identical to a client probing for cross-ws disclosure.
			return nil, "", ErrPluginNotFound
		}
		return nil, "", err
	}
	rc, err := s.blobs.Get(ctx, v.BlobID.String())
	if err != nil {
		return nil, "", err
	}
	return rc, v.ChecksumSha256, nil
}

func (s *PluginService) Publish(ctx context.Context, id, caller uuid.UUID) (PluginView, error) {
	p, err := s.q.GetPlugin(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PluginView{}, ErrPluginNotFound
		}
		return PluginView{}, err
	}
	if err := s.ws.requireRole(ctx, p.OwnerWorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return PluginView{}, err
	}
	if p.LatestVersionID == nil {
		return PluginView{}, fmt.Errorf("plugin: cannot publish without a version")
	}
	updated, err := s.q.PublishPlugin(ctx, id)
	if err != nil {
		return PluginView{}, err
	}
	return pluginRowToView(updated, ""), nil
}

func (s *PluginService) Unpublish(ctx context.Context, id, caller uuid.UUID) (PluginView, error) {
	p, err := s.q.GetPlugin(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PluginView{}, ErrPluginNotFound
		}
		return PluginView{}, err
	}
	if err := s.ws.requireRole(ctx, p.OwnerWorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return PluginView{}, err
	}
	updated, err := s.q.UnpublishPlugin(ctx, id)
	if err != nil {
		return PluginView{}, err
	}
	return pluginRowToView(updated, ""), nil
}

func (s *PluginService) SearchMarketplace(ctx context.Context, q string, limit, offset int) ([]PluginView, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.q.SearchMarketplacePlugins(ctx, dbgen.SearchMarketplacePluginsParams{
		Column1: q,
		Limit:   int32(limit),
		Offset:  int32(offset),
	})
	if err != nil {
		return nil, err
	}
	out := make([]PluginView, len(rows))
	for i, r := range rows {
		out[i] = pluginRowToView(r, "")
	}
	return out, nil
}

// Install — workspace-level. Caller must be owner/editor of installing ws,
// and the plugin must be either owned by that ws (self-install for testing)
// or public.
func (s *PluginService) Install(
	ctx context.Context,
	wsID, callerID, sourcePluginID uuid.UUID,
	pinnedVersionID *uuid.UUID,
) (PluginInstallView, error) {
	if err := s.ws.requireRole(ctx, wsID, callerID, RoleOwner, RoleEditor); err != nil {
		return PluginInstallView{}, err
	}
	p, err := s.q.GetPlugin(ctx, sourcePluginID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PluginInstallView{}, ErrPluginNotFound
		}
		return PluginInstallView{}, err
	}
	if p.OwnerWorkspaceID != wsID && p.Visibility != "public" {
		return PluginInstallView{}, ErrPluginNotPublished
	}
	if pinnedVersionID != nil {
		v, err := s.q.GetPluginVersion(ctx, *pinnedVersionID)
		if err != nil || v.PluginID != sourcePluginID {
			return PluginInstallView{}, fmt.Errorf("pinned_version_id does not belong to this plugin")
		}
	}
	row, err := s.q.CreatePluginInstall(ctx, dbgen.CreatePluginInstallParams{
		WorkspaceID:     wsID,
		SourcePluginID:  sourcePluginID,
		PinnedVersionID: pinnedVersionID,
		InstalledBy:     &callerID,
	})
	if err != nil {
		if isUniqueViolation(err) {
			return PluginInstallView{}, ErrPluginAlreadyInstalled
		}
		return PluginInstallView{}, err
	}
	return PluginInstallView{
		ID:                row.ID,
		WorkspaceID:       row.WorkspaceID,
		SourcePluginID:    row.SourcePluginID,
		PinnedVersionID:   row.PinnedVersionID,
		InstalledBy:       row.InstalledBy,
		InstalledAt:       row.InstalledAt,
		PluginName:        p.Name,
		PluginDescription: p.Description,
	}, nil
}

func (s *PluginService) Uninstall(ctx context.Context, wsID, callerID, installID uuid.UUID) error {
	if err := s.ws.requireRole(ctx, wsID, callerID, RoleOwner, RoleEditor); err != nil {
		return err
	}
	n, err := s.q.DeletePluginInstall(ctx, dbgen.DeletePluginInstallParams{
		ID:          installID,
		WorkspaceID: wsID,
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrPluginInstallNotFound
	}
	return nil
}

func (s *PluginService) ListWorkspaceInstalls(ctx context.Context, wsID, callerID uuid.UUID) ([]PluginInstallView, error) {
	if _, err := s.ws.RoleFor(ctx, wsID, callerID); err != nil {
		return nil, ErrForbidden
	}
	rows, err := s.q.ListPluginInstallsByWorkspace(ctx, wsID)
	if err != nil {
		return nil, err
	}
	out := make([]PluginInstallView, len(rows))
	for i, r := range rows {
		out[i] = PluginInstallView{
			ID:                r.ID,
			WorkspaceID:       r.WorkspaceID,
			SourcePluginID:    r.SourcePluginID,
			PinnedVersionID:   r.PinnedVersionID,
			InstalledBy:       r.InstalledBy,
			InstalledAt:       r.InstalledAt,
			PluginName:        r.PluginName,
			PluginDescription: r.PluginDescription,
		}
	}
	return out, nil
}

// Attach a plugin install to an agent. Agent's workspace must match the
// install's workspace (cross-ws plugin sharing is the marketplace path).
func (s *PluginService) AttachToAgent(ctx context.Context, agentID, callerID, installID uuid.UUID) error {
	agent, err := s.q.GetAgent(ctx, agentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("agent: not found")
		}
		return err
	}
	if err := s.ws.requireRole(ctx, agent.WorkspaceID, callerID, RoleOwner, RoleEditor); err != nil {
		return err
	}
	install, err := s.q.GetPluginInstall(ctx, installID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPluginInstallNotFound
		}
		return err
	}
	if install.WorkspaceID != agent.WorkspaceID {
		return ErrPluginAttachConflict
	}
	_, err = s.q.AttachPluginToAgent(ctx, dbgen.AttachPluginToAgentParams{
		AgentID:         agentID,
		PluginInstallID: installID,
	})
	return err
}

// SetAgentPluginEnabled flips the soft-enable bit on an agent_plugin row
// without unbinding. Used by the frontend "enable" toggle in the agent's
// Plugins section. RBAC mirrors Attach/Detach (workspace owner/editor of
// the agent).
func (s *PluginService) SetAgentPluginEnabled(ctx context.Context, agentID, callerID, installID uuid.UUID, enabled bool) error {
	agent, err := s.q.GetAgent(ctx, agentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("agent: not found")
		}
		return err
	}
	if err := s.ws.requireRole(ctx, agent.WorkspaceID, callerID, RoleOwner, RoleEditor); err != nil {
		return err
	}
	return s.q.SetAgentPluginEnabled(ctx, dbgen.SetAgentPluginEnabledParams{
		AgentID:         agentID,
		PluginInstallID: installID,
		Enabled:         enabled,
	})
}

func (s *PluginService) DetachFromAgent(ctx context.Context, agentID, callerID, installID uuid.UUID) error {
	agent, err := s.q.GetAgent(ctx, agentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("agent: not found")
		}
		return err
	}
	if err := s.ws.requireRole(ctx, agent.WorkspaceID, callerID, RoleOwner, RoleEditor); err != nil {
		return err
	}
	return s.q.DetachPluginFromAgent(ctx, dbgen.DetachPluginFromAgentParams{
		AgentID:         agentID,
		PluginInstallID: installID,
	})
}

func (s *PluginService) ListAgentPlugins(ctx context.Context, agentID, callerID uuid.UUID) ([]AgentPluginView, error) {
	agent, err := s.q.GetAgent(ctx, agentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errors.New("agent: not found")
		}
		return nil, err
	}
	if _, err := s.ws.RoleFor(ctx, agent.WorkspaceID, callerID); err != nil {
		return nil, ErrForbidden
	}
	rows, err := s.q.ListAgentPlugins(ctx, agentID)
	if err != nil {
		return nil, err
	}
	out := make([]AgentPluginView, len(rows))
	for i, r := range rows {
		out[i] = AgentPluginView{
			AgentID:         r.AgentID,
			PluginInstallID: r.PluginInstallID,
			SourcePluginID:  r.SourcePluginID,
			PinnedVersionID: r.PinnedVersionID,
			PluginName:      r.PluginName,
			Description:     r.PluginDescription,
			Enabled:         r.Enabled,
			AttachedAt:      r.AttachedAt,
		}
	}
	return out, nil
}

// helpers ------------------------------------------------------------------

func pluginRowToView(r dbgen.Plugin, latestVersion string) PluginView {
	return PluginView{
		ID:               r.ID,
		OwnerWorkspaceID: r.OwnerWorkspaceID,
		Name:             r.Name,
		Description:      r.Description,
		LatestVersionID:  r.LatestVersionID,
		LatestVersion:    latestVersion,
		Visibility:       r.Visibility,
		PublishedAt:      r.PublishedAt,
		Archived:         r.Archived,
		CreatedAt:        r.CreatedAt,
		UpdatedAt:        r.UpdatedAt,
	}
}

func pluginVersionRowToView(r dbgen.PluginVersion) PluginVersionView {
	return PluginVersionView{
		ID:             r.ID,
		PluginID:       r.PluginID,
		Version:        r.Version,
		Manifest:       json.RawMessage(r.Manifest),
		ChecksumSHA256: r.ChecksumSha256,
		CreatedAt:      r.CreatedAt,
	}
}
