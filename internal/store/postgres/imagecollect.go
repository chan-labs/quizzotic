// SPDX-License-Identifier: Apache-2.0

package postgres

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// ListUnused implements images.Repo.
func (r imageRepo) ListUnused(ctx context.Context, ownerID domain.ID, readyBefore, pendingBefore time.Time, limit int) ([]domain.ID, error) {
	return r.ids(ctx, `SELECT id FROM images WHERE owner_id = ?
		AND ((state = 'ready' AND unreferenced_since <= ?) OR (state = 'pending' AND unreferenced_since <= ?))
		AND NOT EXISTS (SELECT 1 FROM image_refs f WHERE f.image_id = images.id)
		ORDER BY id LIMIT ?`, ownerID.String(), readyBefore.UTC(), pendingBefore.UTC(), limit)
}

// Lock implements images.Repo.
func (r imageRepo) Lock(ctx context.Context, ownerID domain.ID, ids []domain.ID) error {
	for chunk := range slices.Chunk(sortedIDs(ids), imageRefChunk) {
		marks, args := idArgs([]any{ownerID.String()}, chunk)
		q := `SELECT id FROM images WHERE owner_id = ? AND id IN (` + marks + `) ORDER BY id`
		if inTx(r.q) {
			q += ` FOR UPDATE`
		}
		if _, err := r.ids(ctx, q, args...); err != nil {
			return err
		}
	}
	return nil
}

// MarkDeleting implements images.Repo.
func (r imageRepo) MarkDeleting(ctx context.Context, ownerID domain.ID, ids []domain.ID, at time.Time) error {
	for chunk := range slices.Chunk(ids, imageRefChunk) {
		marks, args := idArgs([]any{at.UTC(), ownerID.String()}, chunk)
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

func sortedIDs(ids []domain.ID) []domain.ID {
	out := slices.Clone(ids)
	slices.SortFunc(out, func(a, b domain.ID) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(out)
}
