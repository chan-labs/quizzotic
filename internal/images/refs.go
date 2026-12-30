// SPDX-License-Identifier: Apache-2.0

package images

import (
	"context"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// Ref says that a version of a problem uses an image.
type Ref struct {
	ImageID, ProblemID domain.ID
	Version            int
}

// References keeps the references of problem versions to images, inside the
// caller's transaction. The problems service writes through it, so that a
// version and its references are stored or dropped together.
//
// Whoever locks image rows takes the owner's lock first (as upload does), so
// the order in which one transaction comes to its rows cannot deadlock it with
// another. Collection has to do the same: LockOwner, lock the row, then check
// again that nothing references it.
type References struct{ repo Repo }

// NewReferences builds a References over a repository bound to a transaction.
func NewReferences(r Repo) References { return References{r} }

// Lock locks the owner's images among ids until the transaction ends and
// returns those that may be referenced: the ready ones.
func (x References) Lock(ctx context.Context, ownerID domain.ID, ids []domain.ID) (map[domain.ID]bool, error) {
	if err := x.repo.LockOwner(ctx, ownerID); err != nil {
		return nil, err
	}
	ready, err := x.repo.LockReady(ctx, ownerID, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[domain.ID]bool, len(ready))
	for _, id := range ready {
		out[id] = true
	}
	return out, nil
}

// Add records that the version uses the images, which Lock returned.
func (x References) Add(ctx context.Context, ownerID, problemID domain.ID, version int, ids []domain.ID) error {
	return x.repo.AddRefs(ctx, ownerID, problemID, version, ids)
}

// Release drops every reference of the problem's versions. An image that
// nothing references any more starts its grace period at at.
func (x References) Release(ctx context.Context, ownerID, problemID domain.ID, at time.Time) error {
	// A problem without images does not take the owner's lock. The caller
	// holds the problem's row, so no reference can appear meanwhile.
	refs, err := x.repo.Refs(ctx, ownerID, problemID)
	if err != nil || len(refs) == 0 {
		return err
	}
	if err := x.repo.LockOwner(ctx, ownerID); err != nil {
		return err
	}
	return x.repo.ReleaseRefs(ctx, ownerID, problemID, at.UTC().Truncate(time.Millisecond))
}
