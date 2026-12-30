// SPDX-License-Identifier: Apache-2.0

package problems

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// ErrNotFound is returned when a problem or version does not exist, is
// soft-deleted (unless the method says otherwise), or belongs to another owner.
var ErrNotFound = errors.New("problems: not found")

// ListFilter narrows List. The zero value lists the owner's non-deleted
// problems of every status.
type ListFilter struct {
	Status         Status // empty: any
	IncludeDeleted bool
	// Type, when set, keeps problems whose current version has this type.
	Type string
	// CreatedByKind, when set, keeps problems created by this kind of actor.
	CreatedByKind domain.ActorKind
	// TagID, when set, keeps problems carrying this tag. The caller has
	// resolved it for the same owner.
	TagID domain.ID
	// Query, when set, keeps problems whose current version's prompt contains
	// it as a case-insensitive substring. Matching is literal: wildcard
	// characters in Query have no special meaning.
	Query string
	After domain.ID // keyset cursor: only IDs greater than this
	Limit int       // <= 0: no limit
}

// GetManyChunk is how many IDs GetMany and GetManyCurrent look up per
// statement, under SQLite's historical 999 bound-variable limit.
const GetManyChunk = 900

// LiveEpoch is a live problem's card epoch (see CardEpoch).
type LiveEpoch struct {
	ID    domain.ID
	Epoch int
}

// Current is a problem with its current version.
type Current struct {
	Problem Problem
	Version Version
}

// VersionText is the parts of a stored version that can show images.
type VersionText struct {
	ProblemID                 domain.ID
	Version                   int
	Type, Prompt, Explanation string
	Payload                   json.RawMessage
}

// Repo persists problems and their immutable versions. Every method is scoped
// to the owner it names; another owner's rows are indistinguishable from
// missing ones. Callers that need CreateWithVersion/AppendVersion to be atomic
// with other writes run them inside store.WithTx.
type Repo interface {
	// LockOwner takes the owner's lock for the rest of the transaction, the
	// same one tags.Repo.LockOwner takes. A write to an existing problem takes
	// it before it touches the problem, because other holders of the lock (a
	// seeding run) come to the problem while holding it.
	LockOwner(ctx context.Context, ownerID domain.ID) error

	// Create inserts p and its first version (v.Version must be 1 and
	// p.CurrentVersion 1) in one statement group.
	Create(ctx context.Context, ownerID domain.ID, p Problem, v Version) error

	// Get returns a non-deleted problem, or ErrNotFound.
	Get(ctx context.Context, ownerID, id domain.ID) (Problem, error)

	// GetMany returns the owner's non-deleted problems among ids, ordered by
	// ID. Missing, deleted, other owners' and duplicate IDs yield no row and no
	// error. The lookup is chunked by GetManyChunk, so a list of up to that
	// many IDs is one statement.
	GetMany(ctx context.Context, ownerID domain.ID, ids []domain.ID) ([]Problem, error)

	// GetManyCurrent is GetMany with each problem's current version, in the
	// same number of statements.
	GetManyCurrent(ctx context.Context, ownerID domain.ID, ids []domain.ID) ([]Current, error)

	// GetVersion returns one version of a non-deleted problem, or ErrNotFound.
	GetVersion(ctx context.Context, ownerID, id domain.ID, version int) (Version, error)

	// ListVersions returns all versions of a non-deleted problem, oldest first.
	ListVersions(ctx context.Context, ownerID, id domain.ID) ([]Version, error)

	// ListImageTexts returns up to limit versions, of any age, of the owner's
	// non-deleted problems whose text may show an image (open problems, and
	// those with "![" in the prompt or explanation), ordered by problem and
	// version, after the version (afterID, afterVersion).
	ListImageTexts(ctx context.Context, ownerID, afterID domain.ID, afterVersion, limit int) ([]VersionText, error)

	// CountVersions returns how many versions the owner's problems have,
	// deleted ones included, and how many of those belong to deleted problems.
	CountVersions(ctx context.Context, ownerID domain.ID) (versions, deleted int, err error)

	// List returns the owner's problems ordered by ID.
	List(ctx context.Context, ownerID domain.ID, f ListFilter) ([]Problem, error)

	// LiveEpochs returns every live, non-deleted problem of the owner with its
	// card epoch, CardEpoch over its versions, ordered by ID, in one query.
	LiveEpochs(ctx context.Context, ownerID domain.ID) ([]LiveEpoch, error)

	// ListCurrent is List with each problem's current version, in one query.
	ListCurrent(ctx context.Context, ownerID domain.ID, f ListFilter) ([]Current, error)

	// AppendVersion assigns v the next version number, stores it, and moves
	// the problem's current_version to it (updated_at becomes v.CreatedAt). It returns the stored version, or
	// ErrNotFound for a missing or deleted problem.
	AppendVersion(ctx context.Context, ownerID, id domain.ID, v Version) (Version, error)

	// SetStatus changes the status of a non-deleted problem.
	SetStatus(ctx context.Context, ownerID, id domain.ID, s Status, at time.Time) error

	// SoftDelete marks a problem deleted; versions are kept. Deleting a
	// missing or already-deleted problem returns ErrNotFound.
	SoftDelete(ctx context.Context, ownerID, id domain.ID, at time.Time) error
}
