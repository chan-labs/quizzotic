// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
)

// imageRefChunk is how many image IDs one statement names.
const imageRefChunk = 900

func (r imageRepo) ids(ctx context.Context, q string, args ...any) ([]domain.ID, error) {
	rows, err := r.q.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.ID
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		id, err := domain.ParseID(s)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func idArgs(args []any, ids []domain.ID) (string, []any) {
	for _, id := range ids {
		args = append(args, id.String())
	}
	return "?" + strings.Repeat(", ?", len(ids)-1), args
}

// LockReady implements images.Repo. SQLite write transactions already run one
// at a time, so there is no row to lock.
func (r imageRepo) LockReady(ctx context.Context, ownerID domain.ID, ids []domain.ID) ([]domain.ID, error) {
	sorted := slices.Clone(ids)
	slices.SortFunc(sorted, func(a, b domain.ID) int { return strings.Compare(a.String(), b.String()) })
	var out []domain.ID
	for chunk := range slices.Chunk(slices.Compact(sorted), imageRefChunk) {
		marks, args := idArgs([]any{ownerID.String()}, chunk)
		q := `SELECT id FROM images WHERE owner_id = ? AND state = 'ready' AND id IN (` + marks + `) ORDER BY id`
		got, err := r.ids(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// AddRefs implements images.Repo.
func (r imageRepo) AddRefs(ctx context.Context, ownerID, problemID domain.ID, version int, imageIDs []domain.ID) error {
	for chunk := range slices.Chunk(imageIDs, imageRefChunk) {
		marks, args := idArgs([]any{version, problemID.String(), ownerID.String(), ownerID.String()}, chunk)
		res, err := r.q.ExecContext(ctx, `INSERT INTO image_refs (image_id, problem_id, version)
			SELECT i.id, p.id, CAST(? AS INTEGER) FROM images i, problems p
			WHERE p.id = ? AND p.owner_id = ? AND i.owner_id = ? AND i.id IN (`+marks+`)`, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != int64(len(chunk)) {
			return images.ErrNotFound
		}
	}
	return nil
}

// Refs implements images.Repo.
func (r imageRepo) Refs(ctx context.Context, ownerID, problemID domain.ID) ([]images.Ref, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT f.image_id, f.version FROM image_refs f
		JOIN images i ON i.id = f.image_id
		WHERE i.owner_id = ? AND f.problem_id = ? ORDER BY f.version, f.image_id`, ownerID.String(), problemID.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []images.Ref
	for rows.Next() {
		var s string
		ref := images.Ref{ProblemID: problemID}
		if err := rows.Scan(&s, &ref.Version); err != nil {
			return nil, err
		}
		if ref.ImageID, err = domain.ParseID(s); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// ReleaseRefs implements images.Repo.
func (r imageRepo) ReleaseRefs(ctx context.Context, ownerID, problemID domain.ID, at time.Time) error {
	q := `SELECT id FROM images WHERE owner_id = ?
		AND id IN (SELECT image_id FROM image_refs WHERE problem_id = ?) ORDER BY id`
	used, err := r.ids(ctx, q, ownerID.String(), problemID.String())
	if err != nil {
		return err
	}
	if _, err := r.q.ExecContext(ctx, `DELETE FROM image_refs WHERE problem_id = ?
		AND image_id IN (SELECT id FROM images WHERE owner_id = ?)`, problemID.String(), ownerID.String()); err != nil {
		return err
	}
	for chunk := range slices.Chunk(used, imageRefChunk) {
		marks, args := idArgs([]any{Millis(at), ownerID.String()}, chunk)
		_, err := r.q.ExecContext(ctx, `UPDATE images SET unreferenced_since = ?
			WHERE owner_id = ? AND id IN (`+marks+`)
			AND NOT EXISTS (SELECT 1 FROM image_refs f WHERE f.image_id = images.id)`, args...)
		if err != nil {
			return err
		}
	}
	return nil
}
