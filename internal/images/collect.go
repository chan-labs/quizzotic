// SPDX-License-Identifier: Apache-2.0

package images

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
)

// ShownFunc returns the references to ids that the stored versions of the
// owner's problems that are not deleted show, whether or not they were ever
// recorded. An error means that it cannot tell.
type ShownFunc func(ctx context.Context, ids []domain.ID) ([]Ref, error)

// CollectStore is what collection needs of the store.
type CollectStore interface {
	// Owners returns up to limit user IDs greater than after, ascending.
	Owners(ctx context.Context, after domain.ID, limit int) ([]domain.ID, error)
	// Owner is one pass over one owner. It may remember what it has parsed.
	Owner(ownerID domain.ID) OwnerStore
}

// OwnerStore is one owner's part of a CollectStore.
type OwnerStore interface {
	// Images serves single statements, outside any transaction.
	Images() Repo
	// Shown reads outside any transaction.
	Shown(ctx context.Context, ids []domain.ID) ([]Ref, error)
	// InTx runs fn in one transaction, with a ShownFunc that reads in it.
	InTx(ctx context.Context, fn func(Repo, ShownFunc) error) error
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
			stats, err := c.Collect(ctx)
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
			o := c.store.Owner(owner)
			marked, recorded, err := c.mark(ctx, o, owner)
			stats.Marked += marked
			stats.Recorded += recorded
			// Deletions left from earlier runs go on whatever marking did.
			deleted, failed, ferr, derr := c.delete(ctx, o.Images(), owner)
			stats.Deleted += deleted
			stats.Failed += failed
			handled += marked + recorded + deleted + failed
			if err := errors.Join(err, derr); err != nil {
				stats.FailedOwners++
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
	// Reading the stored text once here parses it before the transaction
	// below, which then only parses what has changed: parsing is slow and
	// SQLite has one writer.
	if _, err := o.Shown(ctx, found); err != nil {
		return 0, 0, err
	}
	err = o.InTx(ctx, func(r Repo, shown ShownFunc) error {
		marked, recorded = 0, 0
		if err := r.LockOwner(ctx, owner); err != nil {
			return err
		}
		if err := r.Lock(ctx, owner, found); err != nil {
			return err
		}
		// Later statements, so they see every reference and upload committed
		// before the locks were granted.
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
		refs, err := shown(ctx, still)
		if err != nil {
			return err
		}
		type version struct {
			problem domain.ID
			n       int
		}
		missing := map[version][]domain.ID{}
		for _, ref := range refs {
			v := version{ref.ProblemID, ref.Version}
			if !slices.Contains(missing[v], ref.ImageID) {
				missing[v] = append(missing[v], ref.ImageID)
				recorded++
			}
		}
		for v, ids := range missing {
			if err := r.AddRefs(ctx, owner, v.problem, v.n, ids); err != nil {
				return err
			}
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
	return marked, recorded, nil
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
		key := Image{ID: id, OwnerID: owner}.Key()
		derr := c.bucket.Delete(ctx, key)
		if errors.Is(derr, bucket.ErrNotFound) {
			derr = nil
		}
		if derr == nil {
			derr = r.DeleteRow(ctx, owner, id)
		}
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
