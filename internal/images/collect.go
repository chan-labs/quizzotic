// SPDX-License-Identifier: Apache-2.0

package images

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/platform"
)

// How long an image is kept before collection.
const (
	// UnreferencedGrace is how long a ready image stays with no reference,
	// counted from its latest upload or the release of its last reference.
	UnreferencedGrace = 72 * time.Hour
	// PendingGrace is how long a pending image stays after its latest upload
	// attempt. It must be far longer than a bucket write can take
	// (bucket.WriteTimeout), so that no upload still running loses its file.
	PendingGrace = time.Hour
)

// What one run of the collector does at most.
const (
	// collectOwnerPage is how many owner IDs are read at once.
	collectOwnerPage = 200
	// collectBatch is how many images of one owner are marked, and how many
	// are deleted, in one run.
	collectBatch = 100
	// collectRunLimit ends a run once this many images were handled; the next
	// run continues with the following owner.
	collectRunLimit = 1000
	// collectRecordLimit is how many missing references one transaction
	// records, one per version and image. An image left without any is still
	// kept, and the next run records it.
	collectRecordLimit = 500
)

// TextRevision changes whenever what an owner's stored text shows does. Its
// counts only grow (versions are immutable and problems are not undeleted), so
// two equal ones mean that nothing changed in between.
type TextRevision struct {
	// Versions counts the versions of the owner's problems, and Deleted those
	// that belong to deleted ones.
	Versions, Deleted int
}

// RevisionFunc reads the owner's TextRevision.
type RevisionFunc func(ctx context.Context) (TextRevision, error)

// CollectStore is what collection needs of the store.
type CollectStore interface {
	// Owners returns up to limit user IDs greater than after, ascending.
	Owners(ctx context.Context, after domain.ID, limit int) ([]domain.ID, error)
	// Owner is one owner's part.
	Owner(ownerID domain.ID) OwnerStore
}

// OwnerStore is one owner's part of a CollectStore.
type OwnerStore interface {
	// Images serves single statements, outside any transaction.
	Images() Repo
	// Revision reads outside any transaction.
	Revision(ctx context.Context) (TextRevision, error)
	// Shown returns the references to ids that the stored versions of the
	// owner's problems that are not deleted show, whether or not they were
	// ever recorded. An error means that it cannot tell. It reads and parses
	// every version, outside any transaction.
	Shown(ctx context.Context, ids []domain.ID) ([]Ref, error)
	// InTx runs fn in one transaction, with a RevisionFunc that reads in it.
	InTx(ctx context.Context, fn func(Repo, RevisionFunc) error) error
}

// CollectStats counts what one run did.
type CollectStats struct {
	// Marked images were marked for deletion and Deleted ones are gone, file
	// and row. Recorded counts references that stored text showed and that
	// had never been recorded.
	Marked, Deleted, Recorded int
	// Failed counts images whose deletion failed and will be retried, and
	// FailedOwners owners that could not be checked.
	Failed, FailedOwners int
}

// Collector deletes images that no problem has referenced for long enough:
// the periodic job of the spec. Any doubt keeps an image. It works one owner
// at a time, and several collectors may share a database.
type Collector struct {
	store  CollectStore
	bucket bucket.Bucket
	clock  domain.Clock
	log    *slog.Logger
	// after is the last owner of a run that reached its limit.
	after domain.ID
}

// NewCollector builds a Collector. b may be nil (no bucket is configured), and
// then collection does nothing: rows stay.
func NewCollector(s CollectStore, b bucket.Bucket, clock domain.Clock, log *slog.Logger) *Collector {
	return &Collector{store: s, bucket: b, clock: clock, log: log}
}

// Run collects every interval until ctx is done. The first run is one interval
// after the start, so it adds nothing to startup.
func (c *Collector) Run(ctx context.Context, interval time.Duration) {
	if c.bucket == nil {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			stats, err := c.collectRecovered(ctx)
			if ctx.Err() != nil {
				return
			}
			attrs := []any{
				slog.Int("marked", stats.Marked), slog.Int("deleted", stats.Deleted),
				slog.Int("references_recorded", stats.Recorded), slog.Int("failed", stats.Failed),
				slog.Int("failed_owners", stats.FailedOwners),
			}
			switch {
			case err != nil:
				c.log.ErrorContext(ctx, "image collection failed", append(attrs, slog.String("error", err.Error()))...)
			case stats != CollectStats{}:
				c.log.InfoContext(ctx, "image collection", attrs...)
			}
		}
	}
}

// collectRecovered is Collect, with a panic outside any one owner turned into
// an error, so that it neither takes the server down nor ends collection.
func (c *Collector) collectRecovered(ctx context.Context) (stats CollectStats, err error) {
	defer c.recovered(ctx, &err)
	return c.Collect(ctx)
}

// recovered, deferred, turns a panic into *err and logs it with its stack.
func (c *Collector) recovered(ctx context.Context, err *error) {
	if p := recover(); p != nil {
		c.log.ErrorContext(ctx, "image collection panic",
			slog.Any("panic", p), slog.String("stack", string(debug.Stack())))
		*err = fmt.Errorf("images: collection panic: %v", p)
	}
}

// Collect is one run. A failure for one owner or image does not stop the
// others; the returned error holds the first of each kind. It is not safe for
// concurrent use of one Collector.
func (c *Collector) Collect(ctx context.Context) (stats CollectStats, err error) {
	ctx, end := platform.TraceMethod(ctx, "images.Collect")
	defer end(&err)
	if c.bucket == nil {
		return stats, nil
	}
	var ownerErr, fileErr error
	after, handled := c.after, 0
	for {
		owners, err := c.store.Owners(ctx, after, collectOwnerPage)
		if err != nil {
			return stats, errors.Join(ownerErr, fileErr, fmt.Errorf("images: list owners: %w", err))
		}
		for _, owner := range owners {
			if err := ctx.Err(); err != nil {
				return stats, errors.Join(ownerErr, fileErr, err)
			}
			if handled >= collectRunLimit {
				c.after = after
				return stats, errors.Join(ownerErr, fileErr)
			}
			after = owner
			marked, recorded, deleted, failed, ferr, err := c.owner(ctx, owner)
			stats.Marked += marked
			stats.Recorded += recorded
			stats.Deleted += deleted
			stats.Failed += failed
			handled += marked + recorded + deleted + failed
			if err != nil {
				stats.FailedOwners++
				if ctx.Err() == nil {
					c.log.ErrorContext(ctx, "image collection failed for an owner",
						slog.String("owner", owner.String()), slog.String("error", err.Error()))
				}
				if ownerErr == nil {
					ownerErr = err
				}
			}
			if fileErr == nil {
				fileErr = ferr
			}
		}
		if len(owners) < collectOwnerPage {
			c.after = domain.Nil
			return stats, errors.Join(ownerErr, fileErr)
		}
	}
}

// owner is one owner's part of a run.
func (c *Collector) owner(ctx context.Context, owner domain.ID) (marked, recorded, deleted, failed int, fileErr, err error) {
	defer c.recovered(ctx, &err)
	o := c.store.Owner(owner)
	marked, recorded, err = c.mark(ctx, o, owner)
	// Deletions left from earlier runs go on whatever marking did.
	deleted, failed, fileErr, derr := c.delete(ctx, o.Images(), owner)
	return marked, recorded, deleted, failed, fileErr, errors.Join(err, derr)
}

// cutoffs are the latest UnreferencedSince that is old enough, for ready and
// for pending images.
func (c *Collector) cutoffs() (now, ready, pending time.Time) {
	now = c.clock.Now().UTC().Truncate(time.Millisecond)
	return now, now.Add(-UnreferencedGrace), now.Add(-PendingGrace)
}

// mark marks the owner's images that are old enough and unused as deleting.
func (c *Collector) mark(ctx context.Context, o OwnerStore, owner domain.ID) (marked, recorded int, err error) {
	_, ready, pending := c.cutoffs()
	found, err := o.Images().ListUnused(ctx, owner, ready, pending, collectBatch)
	if err != nil || len(found) == 0 {
		return 0, 0, err
	}
	// The stored text is read and parsed here, outside the transaction below:
	// that takes long for many or hostile versions, and SQLite has one writer.
	// The revision, read first, tells the transaction whether it still holds.
	before, err := o.Revision(ctx)
	if err != nil {
		return 0, 0, err
	}
	refs, err := o.Shown(ctx, found)
	if err != nil {
		return 0, 0, err
	}
	changed := false
	err = o.InTx(ctx, func(r Repo, revision RevisionFunc) error {
		marked, recorded, changed = 0, 0, false
		if err := r.LockOwner(ctx, owner); err != nil {
			return err
		}
		if err := r.Lock(ctx, owner, found); err != nil {
			return err
		}
		// Later statements, so they see every write, reference and upload
		// committed before the locks were granted.
		at, err := revision(ctx)
		if err != nil {
			return err
		}
		if at != before {
			changed = true
			return nil
		}
		now, ready, pending := c.cutoffs()
		still, err := r.ListUnused(ctx, owner, ready, pending, collectBatch)
		if err != nil {
			return err
		}
		still = slices.DeleteFunc(still, func(id domain.ID) bool { return !slices.Contains(found, id) })
		if len(still) == 0 {
			return nil
		}
		// A reference can be missing: versions written before references were
		// recorded, and imported rows, have none. Record what the text shows.
		if recorded, err = record(ctx, r, owner, refs, still); err != nil {
			return err
		}
		still = slices.DeleteFunc(still, func(id domain.ID) bool {
			return slices.ContainsFunc(refs, func(ref Ref) bool { return ref.ImageID == id })
		})
		marked = len(still)
		return r.MarkDeleting(ctx, owner, still, now)
	})
	if err != nil {
		return 0, 0, err
	}
	if changed {
		c.log.InfoContext(ctx, "image collection: problems changed during the check; leaving the owner for the next run",
			slog.String("owner", owner.String()))
	}
	return marked, recorded, nil
}

// record stores up to collectRecordLimit of the references in refs to the
// images ids, and returns how many.
func record(ctx context.Context, r Repo, owner domain.ID, refs []Ref, ids []domain.ID) (int, error) {
	type version struct {
		problem domain.ID
		n       int
	}
	var order []version
	missing := map[version][]domain.ID{}
	recorded := 0
	for _, ref := range refs {
		v := version{ref.ProblemID, ref.Version}
		if recorded == collectRecordLimit || !slices.Contains(ids, ref.ImageID) || slices.Contains(missing[v], ref.ImageID) {
			continue
		}
		if missing[v] == nil {
			order = append(order, v)
		}
		missing[v] = append(missing[v], ref.ImageID)
		recorded++
	}
	for _, v := range order {
		if err := r.AddRefs(ctx, owner, v.problem, v.n, missing[v]); err != nil {
			return 0, err
		}
	}
	return recorded, nil
}

// delete removes the files and then the rows of the owner's deleting images.
// No lock or transaction is held during a bucket call: a deleting image is
// never used again, so nothing can want its file back.
func (c *Collector) delete(ctx context.Context, r Repo, owner domain.ID) (deleted, failed int, fileErr, err error) {
	ids, err := r.ListDeleting(ctx, owner, collectBatch)
	if err != nil {
		return 0, 0, nil, err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return deleted, failed, fileErr, nil
		}
		derr := c.remove(ctx, r, owner, id)
		if derr == nil {
			deleted++
			continue
		}
		failed++
		if fileErr == nil {
			fileErr = derr
		}
		// To the back of the queue, so that images that keep failing do not
		// hold up the rest.
		if terr := r.Touch(ctx, owner, id, c.clock.Now().UTC().Truncate(time.Millisecond)); terr != nil &&
			!errors.Is(terr, ErrNotFound) {
			return deleted, failed, fileErr, terr
		}
	}
	return deleted, failed, fileErr, nil
}

// remove deletes one image's file and then its row. A panic is that image's
// failure, so it goes to the back of the queue like any other.
func (c *Collector) remove(ctx context.Context, r Repo, owner, id domain.ID) (err error) {
	defer c.recovered(ctx, &err)
	err = c.bucket.Delete(ctx, Image{ID: id, OwnerID: owner}.Key())
	if err != nil && !errors.Is(err, bucket.ErrNotFound) {
		return err
	}
	return r.DeleteRow(ctx, owner, id)
}
