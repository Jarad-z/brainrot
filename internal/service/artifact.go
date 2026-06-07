package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zhangtema/brainrot/internal/blob"
	"github.com/zhangtema/brainrot/internal/events"
	dbgen "github.com/zhangtema/brainrot/pkg/db/generated"
)

type Artifact struct {
	pool *pgxpool.Pool
	q    *dbgen.Queries
	bs   blob.BlobStore
	bus  *events.Bus
}

func NewArtifact(pool *pgxpool.Pool, q *dbgen.Queries, bs blob.BlobStore) *Artifact {
	return &Artifact{pool: pool, q: q, bs: bs}
}

func (a *Artifact) WithBus(b *events.Bus) *Artifact { a.bus = b; return a }

// UploadFromDaemon stores the file and inserts an artifact row keyed to the run.
//
// runtimeID is the authenticated caller (middleware.RuntimeFromCtx). The run is
// looked up scoped to that runtime so a runtime cannot attach artifacts to a
// run it does not own; on mismatch we return ErrRunNotForRuntime before any
// blob is stored or row written.
func (a *Artifact) UploadFromDaemon(ctx context.Context, runtimeID, runID uuid.UUID, filename, mime string, src io.Reader) (uuid.UUID, error) {
	run, err := a.q.GetRunForRuntime(ctx, dbgen.GetRunForRuntimeParams{ID: runID, RuntimeID: runtimeID})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrRunNotForRuntime
		}
		return uuid.Nil, err
	}
	card, err := a.q.GetTaskCard(ctx, run.TaskCardID)
	if err != nil {
		return uuid.Nil, err
	}
	buf, err := io.ReadAll(src)
	if err != nil {
		return uuid.Nil, err
	}
	sum := sha256.Sum256(buf)
	hexSum := hex.EncodeToString(sum[:])
	key, err := a.bs.Put(ctx, filename, mime, bytes.NewReader(buf))
	if err != nil {
		return uuid.Nil, err
	}
	cardID := card.ID
	runIDPtr := runID
	row, err := a.q.InsertArtifact(ctx, dbgen.InsertArtifactParams{
		ProjectID:  card.ProjectID,
		TaskCardID: &cardID,
		TaskRunID:  &runIDPtr,
		Filename:   filename, MimeType: mime, SizeBytes: int64(len(buf)),
		BlobKey: key, Sha256: hexSum, Source: "auto",
	})
	if err != nil {
		return uuid.Nil, err
	}
	if a.bus != nil {
		a.bus.Publish(events.Event{
			Type: events.ArtifactAdded, Scope: "project", ID: card.ProjectID,
			Payload: map[string]any{"artifact": row},
		})
	}
	return row.ID, nil
}

// Get returns the artifact if caller is a member of the project's workspace.
// Returns "artifact not found" for unknown IDs and ErrForbidden for non-members.
func (a *Artifact) Get(ctx context.Context, caller, artifactID uuid.UUID) (dbgen.Artifact, error) {
	art, err := a.q.GetArtifact(ctx, artifactID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Artifact{}, errors.New("artifact not found")
		}
		return dbgen.Artifact{}, err
	}
	proj, err := a.q.GetProject(ctx, art.ProjectID)
	if err != nil {
		return dbgen.Artifact{}, err
	}
	if _, err := a.q.GetMemberRole(ctx, dbgen.GetMemberRoleParams{
		WorkspaceID: proj.WorkspaceID, UserID: caller,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Artifact{}, ErrForbidden
		}
		return dbgen.Artifact{}, err
	}
	return art, nil
}

// GetWithBlob is the user-scoped streaming counterpart to Get: it runs the
// same any-member role check as Get, then opens the blob and returns a
// seekable handle so the handler can serve it via http.ServeContent (Range /
// conditional requests, gap-31). Returns "artifact not found" (→404) for
// unknown IDs and ErrForbidden (→403) for non-members. Mirrors Asset.Get.
//
// `excluded` is NOT consulted: it only governs list visibility / daemon input
// injection, not read access — a caller holding the id may always preview the
// bytes (gap-31 decision point C).
func (a *Artifact) GetWithBlob(ctx context.Context, caller, artifactID uuid.UUID) (dbgen.Artifact, io.ReadSeekCloser, error) {
	art, err := a.q.GetArtifact(ctx, artifactID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Artifact{}, nil, errors.New("artifact not found")
		}
		return dbgen.Artifact{}, nil, err
	}
	proj, err := a.q.GetProject(ctx, art.ProjectID)
	if err != nil {
		return dbgen.Artifact{}, nil, err
	}
	if _, err := a.q.GetMemberRole(ctx, dbgen.GetMemberRoleParams{
		WorkspaceID: proj.WorkspaceID, UserID: caller,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Artifact{}, nil, ErrForbidden
		}
		return dbgen.Artifact{}, nil, err
	}
	rc, err := a.bs.Get(ctx, art.BlobKey)
	if err != nil {
		return dbgen.Artifact{}, nil, err
	}
	return art, rc, nil
}

// GetForDaemon is the daemon-scoped counterpart to Get: no caller-role
// check, but enforces that the artifact's project lives in the runtime's
// workspace and returns a streaming blob handle. Mirrors Asset.GetForDaemon.
func (a *Artifact) GetForDaemon(ctx context.Context, runtimeWorkspaceID, artifactID uuid.UUID) (dbgen.Artifact, io.ReadSeekCloser, error) {
	art, err := a.q.GetArtifact(ctx, artifactID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbgen.Artifact{}, nil, errors.New("artifact not found")
		}
		return dbgen.Artifact{}, nil, err
	}
	proj, err := a.q.GetProject(ctx, art.ProjectID)
	if err != nil {
		return dbgen.Artifact{}, nil, err
	}
	if proj.WorkspaceID != runtimeWorkspaceID {
		return dbgen.Artifact{}, nil, errors.New("artifact belongs to a different workspace")
	}
	rc, err := a.bs.Get(ctx, art.BlobKey)
	if err != nil {
		return dbgen.Artifact{}, nil, err
	}
	return art, rc, nil
}

// SetExcluded toggles artifact.excluded. Owner+editor only; viewer → ErrForbidden;
// unknown artifact → "artifact not found".
func (a *Artifact) SetExcluded(ctx context.Context, caller, artifactID uuid.UUID, excluded bool) error {
	art, err := a.q.GetArtifact(ctx, artifactID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errors.New("artifact not found")
		}
		return err
	}
	proj, err := a.q.GetProject(ctx, art.ProjectID)
	if err != nil {
		return err
	}
	role, err := a.q.GetMemberRole(ctx, dbgen.GetMemberRoleParams{
		WorkspaceID: proj.WorkspaceID, UserID: caller,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrForbidden
		}
		return err
	}
	if role != RoleOwner && role != RoleEditor {
		return ErrForbidden
	}
	return a.q.SetArtifactExcluded(ctx, dbgen.SetArtifactExcludedParams{
		ID: artifactID, Excluded: excluded,
	})
}
