// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"

	"github.com/chan-labs/quizzotic/internal/attempts"
	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/export"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/metrics"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/quizzes"
	"github.com/chan-labs/quizzotic/internal/review"
	"github.com/chan-labs/quizzotic/internal/seed"
	"github.com/chan-labs/quizzotic/internal/settings"
	"github.com/chan-labs/quizzotic/internal/tags"
)

// ErrNotSupported is returned for a backend that is recognized but not built yet.
var ErrNotSupported = errors.New("store: backend not yet supported")

// Store is the single persistence boundary. It will compose each feature's
// Repo interface (Users, Identities, WebSessions, Problems, Tags, Quizzes,
// Attempts, Cards, ReviewSessions, Mastery, TagOperations, Idempotency) as
// those features land; every repo method takes the owner user ID.
type Store interface {
	// WithTx runs fn atomically. fn gets a Store bound to the transaction;
	// returning an error (or panicking) rolls back, nil commits. Calling
	// WithTx on the Store passed to fn joins the same transaction.
	WithTx(ctx context.Context, fn func(tx Store) error) error

	// WithReadTx is WithTx for a unit of work that only reads: the
	// transaction is read-only, so on SQLite it takes no write lock (reads
	// do not queue behind writers) and on Postgres it is BEGIN READ ONLY. A
	// write inside fails on both backends. Calling it inside an open
	// transaction joins that transaction.
	WithReadTx(ctx context.Context, fn func(tx Store) error) error

	// WithSnapshotTx is WithReadTx in which every read sees the database as it
	// was at one moment, whatever commits meanwhile (REPEATABLE READ on
	// Postgres; any SQLite read transaction). Calling it inside an open
	// transaction joins that transaction, with that transaction's isolation.
	WithSnapshotTx(ctx context.Context, fn func(tx Store) error) error

	// Users and Identities are bound to this Store's transaction, if any.
	Users() auth.UserRepo
	Identities() auth.IdentityRepo

	// WebSessions and LoginStates back the browser login flow.
	WebSessions() auth.WebSessionRepo
	LoginStates() auth.LoginStateRepo

	// Settings reads and writes a user's scheduling overrides.
	Settings() settings.Repo

	// Problems stores problems and their immutable versions.
	Problems() problems.Repo

	// Attempts appends answers; attempts are never updated or deleted.
	Attempts() attempts.Repo

	// Cards stores the card projection, which is derived from Attempts and
	// can be dropped and rebuilt at any time.
	Cards() review.Repo

	// Sessions stores review and quiz sessions: the frozen lists served to a
	// client. Whether an item is answered is derived from Attempts.
	Sessions() review.SessionRepo

	// Mastery stores the tag mastery projection, which is derived from Cards
	// and can be dropped and rebuilt at any time.
	Mastery() metrics.Repo

	// MasterySnapshots stores the daily per-tag mastery rollup.
	MasterySnapshots() metrics.SnapshotRepo

	// Tags stores tags, aliases and problem-to-tag mappings.
	Tags() tags.Repo

	// Images stores the rows of uploaded images; the files are in the bucket.
	Images() images.Repo

	// Quizzes stores quizzes and their ordered items.
	Quizzes() quizzes.Repo

	// TagOperations stores the tag evolution audit trail and its snapshots.
	TagOperations() tags.OpRepo

	// SeedKeys maps seed-file keys to the rows they created.
	SeedKeys() seed.KeyRepo

	// Export reads and writes whole rows of a user's source-of-truth tables
	// for `quizzotic admin export` and `admin import`.
	Export() export.Repo

	// Idempotency stores POST responses for Idempotency-Key replay.
	Idempotency() platform.IdempotencyRepo

	// Migrate applies pending embedded migrations and returns the versions applied.
	Migrate(ctx context.Context) ([]int64, error)

	// Close releases the underlying connections.
	Close() error
}

// run is WithReadTx when ctx was marked with platform.ReadOnlyTx, else WithTx.
// The InTx adapters below go through it, so a read-only service picks the
// read-only transaction by marking its context.
func run(ctx context.Context, s Store, fn func(tx Store) error) error {
	if platform.IsReadOnlyTx(ctx) {
		return s.WithReadTx(ctx, fn)
	}
	return s.WithTx(ctx, fn)
}

// AuthTx adapts a Store to auth.Transactor: each InTx call is one store
// transaction with transaction-bound repositories.
func AuthTx(s Store) auth.Transactor { return authTx{s} }

type authTx struct{ s Store }

func (a authTx) InTx(ctx context.Context, fn func(auth.Repos) error) error {
	return run(ctx, a.s, func(tx Store) error {
		return fn(auth.Repos{Users: tx.Users(), Identities: tx.Identities()})
	})
}

// ProblemsTx adapts a Store to problems.Transactor.
func ProblemsTx(s Store) problems.Transactor { return problemsTx{s} }

type problemsTx struct{ s Store }

func (a problemsTx) InTx(ctx context.Context, fn func(problems.Repo, problems.ImageRefs) error) error {
	return run(ctx, a.s, func(tx Store) error { return fn(tx.Problems(), imageRefs(tx)) })
}

// imageRefs is what a problem write records its images through, bound to tx.
func imageRefs(tx Store) problems.ImageRefs { return images.NewReferences(tx.Images()) }

// ProblemsEditTx is ProblemsTx whose edits also supply the major-edit handler
// bound to the edit's own transaction (problems.EditTransactor), so a major
// edit and the card epoch change are atomic. majorEdit builds the handler for
// a transaction, for example Cards.MajorEdit.
func ProblemsEditTx(s Store, majorEdit func(tx Store) problems.MajorEditHandler) problems.Transactor {
	return problemsEditTx{problemsTx{s}, majorEdit}
}

type problemsEditTx struct {
	problemsTx
	majorEdit func(tx Store) problems.MajorEditHandler
}

func (a problemsEditTx) InEditTx(ctx context.Context, fn func(problems.Repo, problems.ImageRefs, problems.MajorEditHandler) error) error {
	return run(ctx, a.s, func(tx Store) error { return fn(tx.Problems(), imageRefs(tx), a.majorEdit(tx)) })
}

// AttemptsTx adapts a Store to attempts.Transactor.
func AttemptsTx(s Store) attempts.Transactor { return attemptsTx{s} }

type attemptsTx struct{ s Store }

func (a attemptsTx) InTx(ctx context.Context, fn func(attempts.Repo) error) error {
	return run(ctx, a.s, func(tx Store) error { return fn(tx.Attempts()) })
}

// AttemptsCardTx is AttemptsTx whose transactions also supply the card updater
// bound to the same transaction (attempts.CardTransactor), so an attempt and
// its card are written atomically. cards builds the updater for a transaction,
// for example Cards.CardUpdater.
func AttemptsCardTx(s Store, cards func(tx Store) attempts.CardUpdater) attempts.Transactor {
	return attemptsCardTx{attemptsTx{s}, cards}
}

type attemptsCardTx struct {
	attemptsTx
	cards func(tx Store) attempts.CardUpdater
}

func (a attemptsCardTx) InCardTx(ctx context.Context, fn func(attempts.Repo, attempts.CardUpdater) error) error {
	return run(ctx, a.s, func(tx Store) error { return fn(tx.Attempts(), a.cards(tx)) })
}

// ProblemsBatchTx adapts a Store to problems.BatchTransactor: problems and
// their tags are written in one store transaction.
func ProblemsBatchTx(s Store) problems.BatchTransactor { return problemsBatchTx{s: s} }

type problemsBatchTx struct {
	s Store
	m *Mastery // nil: the batch does not refresh mastery
}

func (a problemsBatchTx) InBatchTx(ctx context.Context, fn func(problems.BatchScope) error) error {
	return run(ctx, a.s, func(tx Store) error {
		sc := problems.BatchScope{Problems: tx.Problems(), Tags: tags.NewBinder(tx.Tags()), Images: imageRefs(tx)}
		if a.m != nil {
			sc.Created = a.m.Projector(tx).UpdateProblem
		}
		return fn(sc)
	})
}

// SettingsTx adapts a Store to settings.Transactor.
func SettingsTx(s Store) settings.Transactor { return settingsTx{s} }

type settingsTx struct{ s Store }

func (a settingsTx) InTx(ctx context.Context, fn func(settings.Repos) error) error {
	return run(ctx, a.s, func(tx Store) error {
		return fn(settings.Repos{Settings: tx.Settings()})
	})
}

// TagsTx adapts a Store to tags.Transactor. It is for tests of the tag rules
// alone: operations through it do not rebuild mastery. Production uses
// Mastery.TagsTx, and tags.Repos fails loudly when it has neither.
func TagsTx(s Store) tags.Transactor { return tagsTx{s: s} }

type tagsTx struct {
	s Store
	m *Mastery // nil: operations do not rebuild mastery
}

func (a tagsTx) InTx(ctx context.Context, fn func(tags.Repos) error) error {
	return run(ctx, a.s, func(tx Store) error {
		r := tags.Repos{Tags: tx.Tags(), Ops: tx.TagOperations(), Problems: problems.NewReader(tx.Problems())}
		if a.m != nil {
			r.Mastery = tagMastery{tx: tx, m: *a.m}
		} else {
			r.SkipMastery = true
		}
		return fn(r)
	})
}

// ImagesTx adapts a Store to images.Transactor.
func ImagesTx(s Store) images.Transactor { return imagesTx{s} }

type imagesTx struct{ s Store }

func (a imagesTx) InTx(ctx context.Context, fn func(images.Repo) error) error {
	return run(ctx, a.s, func(tx Store) error { return fn(tx.Images()) })
}

// ImageCollection adapts a Store to images.CollectStore. Its owners are all
// users, from the same read admin rebuild uses; everything else it does is one
// owner's.
func ImageCollection(s Store) images.CollectStore { return imageCollection{s} }

type imageCollection struct{ s Store }

func (a imageCollection) Owners(ctx context.Context, after domain.ID, limit int) ([]domain.ID, error) {
	return a.s.Users().ListIDs(ctx, after, limit)
}

func (a imageCollection) Owner(ownerID domain.ID) images.OwnerStore {
	return imageOwner{a.s, ownerID}
}

type imageOwner struct {
	s       Store
	ownerID domain.ID
}

func (a imageOwner) Images() images.Repo { return a.s.Images() }

func (a imageOwner) Revision(ctx context.Context) (images.TextRevision, error) {
	return a.revision(ctx, a.s)
}

func (a imageOwner) revision(ctx context.Context, s Store) (images.TextRevision, error) {
	versions, deleted, err := s.Problems().CountVersions(ctx, a.ownerID)
	return images.TextRevision{Versions: versions, Deleted: deleted}, err
}

func (a imageOwner) InTx(ctx context.Context, fn func(images.Repo, images.RevisionFunc) error) error {
	return run(ctx, a.s, func(tx Store) error {
		return fn(tx.Images(), func(ctx context.Context) (images.TextRevision, error) { return a.revision(ctx, tx) })
	})
}

func (a imageOwner) Shown(ctx context.Context, ids []domain.ID) ([]images.Ref, error) {
	var out []images.Ref
	err := problems.ShownImages(ctx, a.s.Problems(), a.ownerID, ids,
		func(problemID domain.ID, version int, imageID domain.ID) {
			out = append(out, images.Ref{ImageID: imageID, ProblemID: problemID, Version: version})
		})
	return out, err
}

// QuizzesTx adapts a Store to quizzes.Transactor.
func QuizzesTx(s Store) quizzes.Transactor { return quizzesTx{s} }

type quizzesTx struct{ s Store }

func (a quizzesTx) InTx(ctx context.Context, fn func(quizzes.Repo) error) error {
	return run(ctx, a.s, func(tx Store) error { return fn(tx.Quizzes()) })
}

// SeedTx adapts a Store to seed.Transactor. Each InTx call builds fresh
// problems, tags and quizzes services over one store transaction, so a seed
// file applies completely or not at all and every write passes the services'
// rules. m is the mastery wiring: a seed file's major edits start a new card
// epoch, and its publishes, retirements and tag changes refresh mastery, like
// any other write, all in the seed transaction.
func SeedTx(s Store, clock domain.Clock, ids *domain.IDGenerator, m Mastery) seed.Transactor {
	return seedTx{s, clock, ids, m}
}

type seedTx struct {
	s     Store
	clock domain.Clock
	ids   *domain.IDGenerator
	m     Mastery
}

func (a seedTx) InTx(ctx context.Context, fn func(seed.Services) error) error {
	return run(ctx, a.s, func(tx Store) error {
		ps := problems.NewService(tx.Problems(), ProblemsTx(tx), a.clock, a.ids,
			problems.WithMajorEditHandler(a.m.MajorEdit(tx)))
		return fn(seed.Services{
			Problems: ps,
			Tags:     tags.NewService(a.m.TagsTx(tx), a.clock, a.ids),
			Quizzes:  quizzes.NewService(QuizzesTx(tx), ps, a.clock, a.ids),
			Keys:     tx.SeedKeys(),
			Clock:    a.clock,
		})
	})
}
