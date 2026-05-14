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
func (a *Artifact) UploadFromDaemon(ctx context.Context, runID uuid.UUID, filename, mime string, src io.Reader) (uuid.UUID, error) {
	run, err := a.q.GetRun(ctx, runID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return uuid.Nil, ErrNotMember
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
