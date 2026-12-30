// SPDX-License-Identifier: Apache-2.0

package images

import (
	"context"
	"errors"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// ErrNotFound: the image does not exist or belongs to another owner.
var ErrNotFound = errors.New("images: not found")

// Repo persists image rows. Every method is scoped to the owner it names;
// another owner's rows are indistinguishable from missing ones.
type Repo interface {
	// LockOwner serializes the owner's uploads for the rest of the
	// transaction, so the quota check and the new row are atomic. It must be
	// called inside a transaction.
	LockOwner(ctx context.Context, ownerID domain.ID) error

	// Get returns the image in any state, or ErrNotFound.
	Get(ctx context.Context, ownerID, id domain.ID) (Image, error)

	// GetByHash returns the owner's image with this hash that is not being
	// deleted, or ErrNotFound. Inside a transaction it locks the row until the
	// transaction ends, so it cannot be marked deleting meanwhile.
	GetByHash(ctx context.Context, ownerID domain.ID, sha256 string) (Image, error)

	// ListReady returns up to limit ready images with IDs greater than after,
	// ordered by ID.
	ListReady(ctx context.Context, ownerID, after domain.ID, limit int) ([]Image, error)

	// Lookup returns the owner's ready images among ids, in no particular
	// order. It locks nothing.
	Lookup(ctx context.Context, ownerID domain.ID, ids []domain.ID) ([]Image, error)

	// Usage is the total size of all the owner's image rows, whatever their
	// state: every image not yet deleted counts against the quota.
	Usage(ctx context.Context, ownerID domain.ID) (int64, error)

	// Insert adds img, which must be owned by ownerID. It fails when the owner
	// already has an image with the same hash that is not being deleted.
	Insert(ctx context.Context, ownerID domain.ID, img Image) error

	// Touch restarts the grace period of an image.
	Touch(ctx context.Context, ownerID, id domain.ID, at time.Time) error

	// MarkReady moves a pending image to ready and leaves a ready one as it
	// is. A missing image or one being deleted is ErrNotFound.
	MarkReady(ctx context.Context, ownerID, id domain.ID) error

	// LockReady returns the owner's ready images among ids, ascending. Inside
	// a transaction it locks their rows, in that order, until the transaction
	// ends, so none can be marked deleting meanwhile.
	LockReady(ctx context.Context, ownerID domain.ID, ids []domain.ID) ([]domain.ID, error)

	// AddRefs records that the version uses each of the distinct images. An
	// image or problem that is not the owner's is ErrNotFound.
	AddRefs(ctx context.Context, ownerID, problemID domain.ID, version int, imageIDs []domain.ID) error

	// Refs returns the references of the owner's problem, ordered by version
	// and image.
	Refs(ctx context.Context, ownerID, problemID domain.ID) ([]Ref, error)

	// ReleaseRefs drops every reference of the owner's problem, locking the
	// images first. Those left with no reference get at as UnreferencedSince.
	ReleaseRefs(ctx context.Context, ownerID, problemID domain.ID, at time.Time) error

	// ListUnused returns up to limit of the owner's images that nothing
	// references and that are old enough to collect, ascending: ready ones
	// with UnreferencedSince at or before readyBefore, and pending ones with
	// it at or before pendingBefore.
	ListUnused(ctx context.Context, ownerID domain.ID, readyBefore, pendingBefore time.Time, limit int) ([]domain.ID, error)

	// Lock locks the owner's images among ids, in any state, in ascending
	// order until the transaction ends.
	Lock(ctx context.Context, ownerID domain.ID, ids []domain.ID) error

	// MarkDeleting moves the owner's images among ids that nothing references
	// to deleting. Their UnreferencedSince becomes at, which from then on
	// orders the deletions.
	MarkDeleting(ctx context.Context, ownerID domain.ID, ids []domain.ID, at time.Time) error

	// ListDeleting returns up to limit of the owner's deleting images, the one
	// waiting longest (by UnreferencedSince, then ID) first.
	ListDeleting(ctx context.Context, ownerID domain.ID, limit int) ([]domain.ID, error)

	// DeleteRow removes the owner's image if it is deleting. A missing image,
	// or one in another state, is left alone and is no error.
	DeleteRow(ctx context.Context, ownerID, id domain.ID) error
}

// Transactor runs fn in one store transaction.
type Transactor interface {
	InTx(ctx context.Context, fn func(Repo) error) error
}
