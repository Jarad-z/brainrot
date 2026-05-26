package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Asset struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	ws   *Workspace
	proj *Project
	bs   blob.BlobStore
	bus  *events.Bus
}

func NewAsset(pool *pgxpool.Pool, q *dbgen.Queries, ws *Workspace, proj *Project, bs blob.BlobStore) *Asset {
	return &Asset{pool: pool, q: q, ws: ws, proj: proj, bs: bs}
}

func (a *Asset) WithBus(bus *events.Bus) *Asset { a.bus = bus; return a }

// Upload reads src fully into memory to compute sha256, then stores via
// BlobStore. For very large files, replace with a tee+hash pipeline that
// streams; out-of-scope for v1.
func (a *Asset) Upload(ctx context.Context, caller, projectID uuid.UUID, filename, mime string, src io.Reader) (dbgen.Asset, error) {
	p, err := a.proj.Get(ctx, caller, projectID)
	if err != nil {
		return dbgen.Asset{}, err
	}
	if err := a.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor); err != nil {
		return dbgen.Asset{}, err
	}
	buf, err := io.ReadAll(src)
	if err != nil {
		return dbgen.Asset{}, err
	}
	sum := sha256.Sum256(buf)
	digest := hex.EncodeToString(sum[:])
	key, err := a.bs.Put(ctx, filename, mime, bytes.NewReader(buf))
	if err != nil {
		return dbgen.Asset{}, err
	}
	row, err := a.q.InsertAsset(ctx, dbgen.InsertAssetParams{
		ProjectID:  projectID,
		Filename:   filename,
		MimeType:   mime,
		SizeBytes:  int64(len(buf)),
		BlobKey:    key,
		Sha256:     digest,
		UploadedBy: caller,
	})
	if err != nil {
		return row, err
	}
	if a.bus != nil {
		a.bus.Publish(events.Event{
			Type: events.AssetAdded, Scope: "project", ID: projectID,
			Payload: map[string]any{"asset": row},
		})
	}
	return row, nil
}

func (a *Asset) Get(ctx context.Context, caller, assetID uuid.UUID) (dbgen.Asset, io.ReadCloser, error) {
	row, err := a.q.GetAsset(ctx, assetID)
	if err != nil {
		return dbgen.Asset{}, nil, err
	}
	p, err := a.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return dbgen.Asset{}, nil, err
	}
	if err := a.ws.requireRole(ctx, p.WorkspaceID, caller, RoleOwner, RoleEditor, RoleViewer); err != nil {
		return dbgen.Asset{}, nil, err
	}
	rc, err := a.bs.Get(ctx, row.BlobKey)
	if err != nil {
		return dbgen.Asset{}, nil, err
	}
	return row, rc, nil
}

func (a *Asset) ListByProject(ctx context.Context, caller, projectID uuid.UUID) ([]dbgen.Asset, error) {
	if _, err := a.proj.Get(ctx, caller, projectID); err != nil {
		return nil, err
	}
	return a.q.ListAssetsByProject(ctx, projectID)
}

// ListByProjectForDaemon is the daemon-scoped list: no user check, but enforces
// that the project lives in the runtime's workspace. Used by ClaimTasks to
// attach the asset manifest to ClaimedTask.
func (a *Asset) ListByProjectForDaemon(ctx context.Context, runtimeWorkspaceID, projectID uuid.UUID) ([]dbgen.Asset, error) {
	p, err := a.q.GetProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if p.WorkspaceID != runtimeWorkspaceID {
		return nil, errors.New("project belongs to a different workspace")
	}
	return a.q.ListAssetsByProject(ctx, projectID)
}

// GetForDaemon is the daemon-scoped counterpart to Get: no user-role check,
// but enforces that the asset's project lives in the runtime's workspace.
// The handler is expected to have already verified runtime credentials via
// RequireRuntime middleware and to pass in the runtime's workspace_id.
func (a *Asset) GetForDaemon(ctx context.Context, runtimeWorkspaceID, assetID uuid.UUID) (dbgen.Asset, io.ReadCloser, error) {
	row, err := a.q.GetAsset(ctx, assetID)
	if err != nil {
		return dbgen.Asset{}, nil, err
	}
	p, err := a.q.GetProject(ctx, row.ProjectID)
	if err != nil {
		return dbgen.Asset{}, nil, err
	}
	if p.WorkspaceID != runtimeWorkspaceID {
		return dbgen.Asset{}, nil, errors.New("asset belongs to a different workspace")
	}
	rc, err := a.bs.Get(ctx, row.BlobKey)
	if err != nil {
		return dbgen.Asset{}, nil, err
	}
	return row, rc, nil
}
