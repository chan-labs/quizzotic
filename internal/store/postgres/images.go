// SPDX-License-Identifier: Apache-2.0

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/imagefile"
	"github.com/chan-labs/quizzotic/internal/images"
)

// Images implements store.Store.
func (s *Store) Images() images.Repo { return imageRepo{s.q} }

type imageRepo struct{ q execer }

const imageCols = `id, owner_id, sha256, media_type, bytes, width, height, frames, state,
	unreferenced_since, created_by_kind, created_by_user_id, created_by_client_id, created_at`

func scanImage(r scanner) (images.Image, error) {
	var (
		i                             images.Image
		id, owner, media, state, kind string
		actorUID                      string
		since, created                time.Time
	)
	if err := r.Scan(&id, &owner, &i.SHA256, &media, &i.Bytes, &i.Width, &i.Height, &i.Frames, &state,
		&since, &kind, &actorUID, &i.CreatedBy.ClientID, &created); err != nil {
		return images.Image{}, err
	}
	var err error
	if i.ID, err = domain.ParseID(id); err != nil {
		return images.Image{}, err
	}
	if i.OwnerID, err = domain.ParseID(owner); err != nil {
		return images.Image{}, err
	}
	if i.CreatedBy.UserID, err = parseActorUser(actorUID); err != nil {
		return images.Image{}, err
	}
	i.MediaType, i.State = imagefile.MediaType(media), images.State(state)
	i.CreatedBy.Kind = domain.ActorKind(kind)
	i.UnreferencedSince, i.CreatedAt = since.UTC(), created.UTC()
	return i, nil
}

func (r imageRepo) one(ctx context.Context, q string, args ...any) (images.Image, error) {
	i, err := scanImage(r.q.QueryRowContext(ctx, q, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return images.Image{}, images.ErrNotFound
	}
	return i, err
}

// LockOwner implements images.Repo.
func (r imageRepo) LockOwner(ctx context.Context, ownerID domain.ID) error {
	return lockOwner(ctx, r.q, ownerID)
}

// Get implements images.Repo.
func (r imageRepo) Get(ctx context.Context, ownerID, id domain.ID) (images.Image, error) {
	return r.one(ctx, `SELECT `+imageCols+` FROM images WHERE owner_id = ? AND id = ?`, ownerID.String(), id.String())
}

// GetByHash implements images.Repo.
func (r imageRepo) GetByHash(ctx context.Context, ownerID domain.ID, sha256 string) (images.Image, error) {
	q := `SELECT ` + imageCols + ` FROM images WHERE owner_id = ? AND sha256 = ? AND state <> 'deleting'`
	if inTx(r.q) {
		q += ` FOR UPDATE`
	}
	return r.one(ctx, q, ownerID.String(), sha256)
}

// ListReady implements images.Repo.
func (r imageRepo) ListReady(ctx context.Context, ownerID, after domain.ID, limit int) ([]images.Image, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT `+imageCols+` FROM images
		WHERE owner_id = ? AND state = 'ready' AND id > ? ORDER BY id LIMIT ?`,
		ownerID.String(), after.String(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []images.Image
	for rows.Next() {
		i, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Lookup implements images.Repo.
func (r imageRepo) Lookup(ctx context.Context, ownerID domain.ID, ids []domain.ID) ([]images.Image, error) {
	var out []images.Image
	for chunk := range slices.Chunk(ids, imageRefChunk) {
		got, err := r.lookupChunk(ctx, ownerID, chunk)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

func (r imageRepo) lookupChunk(ctx context.Context, ownerID domain.ID, ids []domain.ID) ([]images.Image, error) {
	marks, args := idArgs([]any{ownerID.String()}, ids)
	rows, err := r.q.QueryContext(ctx, `SELECT `+imageCols+` FROM images
		WHERE owner_id = ? AND state = 'ready' AND id IN (`+marks+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []images.Image
	for rows.Next() {
		i, err := scanImage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// Usage implements images.Repo.
func (r imageRepo) Usage(ctx context.Context, ownerID domain.ID) (int64, error) {
	var n int64
	err := r.q.QueryRowContext(ctx, `SELECT COALESCE(SUM(bytes), 0) FROM images WHERE owner_id = ?`, ownerID.String()).Scan(&n)
	return n, err
}

// Insert implements images.Repo.
func (r imageRepo) Insert(ctx context.Context, ownerID domain.ID, i images.Image) error {
	if i.OwnerID != ownerID {
		return errors.New("postgres: image owner mismatch")
	}
	_, err := r.q.ExecContext(ctx, `INSERT INTO images (`+imageCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		i.ID.String(), ownerID.String(), i.SHA256, string(i.MediaType), i.Bytes, i.Width, i.Height, i.Frames,
		string(i.State), i.UnreferencedSince.UTC(), string(i.CreatedBy.Kind), actorUser(i.CreatedBy),
		i.CreatedBy.ClientID, i.CreatedAt.UTC())
	return err
}

// Touch implements images.Repo.
func (r imageRepo) Touch(ctx context.Context, ownerID, id domain.ID, at time.Time) error {
	return r.update(ctx, `UPDATE images SET unreferenced_since = ? WHERE owner_id = ? AND id = ?`,
		at.UTC(), ownerID.String(), id.String())
}

// MarkReady implements images.Repo.
func (r imageRepo) MarkReady(ctx context.Context, ownerID, id domain.ID) error {
	return r.update(ctx, `UPDATE images SET state = 'ready' WHERE owner_id = ? AND id = ? AND state <> 'deleting'`,
		ownerID.String(), id.String())
}

func (r imageRepo) update(ctx context.Context, q string, args ...any) error {
	res, err := r.q.ExecContext(ctx, q, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return images.ErrNotFound
	}
	return err
}
