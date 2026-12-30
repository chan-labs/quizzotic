// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"slices"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// ListUnused implements images.Repo.
func (r imageRepo) ListUnused(ctx context.Context, ownerID domain.ID, readyBefore, pendingBefore time.Time, limit int) ([]domain.ID, error) {
	return r.ids(ctx, `SELECT id FROM images WHERE owner_id = ?
		AND ((state = 'ready' AND unreferenced_since <= ?) OR (state = 'pending' AND unreferenced_since <= ?))
		AND NOT EXISTS (SELECT 1 FROM image_refs f WHERE f.image_id = images.id)
		ORDER BY id LIMIT ?`, ownerID.String(), Millis(readyBefore), Millis(pendingBefore), limit)
}

// Lock implements images.Repo. SQLite write transactions already run one at a
// time, so there is no row to lock.
func (r imageRepo) Lock(context.Context, domain.ID, []domain.ID) error { return nil }

// MarkDeleting implements images.Repo.
func (r imageRepo) MarkDeleting(ctx context.Context, ownerID domain.ID, ids []domain.ID, at time.Time) error {
	for chunk := range slices.Chunk(ids, imageRefChunk) {
		marks, args := idArgs([]any{Millis(at), ownerID.String()}, chunk)
		if _, err := r.q.ExecContext(ctx, `UPDATE images SET state = 'deleting', unreferenced_since = ?
			WHERE owner_id = ? AND id IN (`+marks+`)
			AND NOT EXISTS (SELECT 1 FROM image_refs f WHERE f.image_id = images.id)`, args...); err != nil {
			return err
		}
	}
	return nil
}

// ListDeleting implements images.Repo.
func (r imageRepo) ListDeleting(ctx context.Context, ownerID domain.ID, limit int) ([]domain.ID, error) {
	return r.ids(ctx, `SELECT id FROM images WHERE owner_id = ? AND state = 'deleting'
		ORDER BY unreferenced_since, id LIMIT ?`, ownerID.String(), limit)
}

// DeleteRow implements images.Repo.
func (r imageRepo) DeleteRow(ctx context.Context, ownerID, id domain.ID) error {
	_, err := r.q.ExecContext(ctx, `DELETE FROM images WHERE owner_id = ? AND id = ? AND state = 'deleting'`,
		ownerID.String(), id.String())
	return err
}
