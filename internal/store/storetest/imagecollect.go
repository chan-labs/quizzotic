// SPDX-License-Identifier: Apache-2.0

package storetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

// memBucket is a bucket in memory. put and del, when set, run before a write
// or a delete and may fail it.
type memBucket struct {
	mu      sync.Mutex
	objects map[string]bool
	put     func(key string) error
	del     func(key string) error
}

func (b *memBucket) Put(_ context.Context, key string, _ []byte, _ string) error {
	if b.put != nil {
		if err := b.put(key); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objects[key] = true
	return nil
}

func (b *memBucket) Get(context.Context, string) (bucket.Object, error) {
	return bucket.Object{}, bucket.ErrNotFound
}

func (b *memBucket) Delete(_ context.Context, key string) error {
	if b.del != nil {
		if err := b.del(key); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.objects[key] {
		return bucket.ErrNotFound
	}
	delete(b.objects, key)
	return nil
}

func (b *memBucket) has(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.objects[key]
}

type collectFixture struct {
	s        store.Store
	ada, bob domain.ID
	bucket   *memBucket
	clock    *domain.FakeClock
	ids      *domain.IDGenerator
	images   *images.Service
	probs    *problems.Service
}

// collectStart is where every fixture's clock starts.
var collectStart = t0.Add(100 * 24 * time.Hour)

func newCollectFixture(t *testing.T, newStore NewStore) *collectFixture {
	t.Helper()
	s, _ := newStore(t)
	f := &collectFixture{s: s, bucket: &memBucket{objects: map[string]bool{}},
		clock: domain.NewFakeClock(collectStart), ids: domain.NewIDGenerator(domain.SystemClock{})}
	a, b := newUser(f.ids, "ada"), newUser(f.ids, "bob")
	for _, err := range []error{s.Users().Create(t.Context(), a), s.Users().Create(t.Context(), b)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f.ada, f.bob = a.ID, b.ID
	f.images = images.NewService(s.Images(), store.ImagesTx(s), f.clock, f.ids,
		images.Options{Bucket: f.bucket, MaxBytes: 1 << 20, QuotaBytes: 1 << 30})
	f.probs = problems.NewService(s.Problems(), store.ProblemsTx(s), f.clock, f.ids)
	return f
}

func (f *collectFixture) collector() *images.Collector {
	return images.NewCollector(store.ImageCollection(f.s), f.bucket, f.clock, slog.New(slog.DiscardHandler))
}

func (f *collectFixture) collect(t *testing.T) images.CollectStats {
	t.Helper()
	stats, err := f.collector().Collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return stats
}

func (f *collectFixture) upload(t *testing.T, owner domain.ID, seed uint64) images.Image {
	t.Helper()
	img, _, err := f.images.Upload(t.Context(), domain.Actor{Kind: domain.ActorHuman, UserID: owner},
		testimage.PNG(8, 8, seed))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// state is the image's state, or "" when the row is gone.
func (f *collectFixture) state(t *testing.T, img images.Image) images.State {
	t.Helper()
	got, err := f.s.Images().Get(t.Context(), img.OwnerID, img.ID)
	if errors.Is(err, images.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return got.State
}

func (f *collectFixture) kept(t *testing.T, what string, imgs ...images.Image) {
	t.Helper()
	for _, i := range imgs {
		if got := f.state(t, i); got == "" || got == images.StateDeleting || !f.bucket.has(i.Key()) {
			t.Errorf("%s was collected (state %q, file %v)", what, got, f.bucket.has(i.Key()))
		}
	}
}

func (f *collectFixture) gone(t *testing.T, what string, imgs ...images.Image) {
	t.Helper()
	for _, i := range imgs {
		if got := f.state(t, i); got != "" || f.bucket.has(i.Key()) {
			t.Errorf("%s was not collected (state %q, file %v)", what, got, f.bucket.has(i.Key()))
		}
	}
}

func shows(i images.Image) string { return "![a](image:" + i.ID.String() + ")" }

// unrecorded stores a problem whose text shows images without recording the
// references, as versions written before they were recorded and imports do.
func (f *collectFixture) unrecorded(t *testing.T, owner domain.ID, typ, prompt, explanation, payload string) domain.ID {
	t.Helper()
	id := f.ids.New()
	actor := domain.Actor{Kind: domain.ActorHuman, UserID: owner}
	err := f.s.Problems().Create(t.Context(), owner,
		problems.Problem{ID: id, OwnerID: owner, Status: problems.StatusDraft, CurrentVersion: 1,
			CreatedBy: actor, CreatedAt: t0, UpdatedAt: t0},
		problems.Version{ProblemID: id, Version: 1, Type: typ, Prompt: prompt, Explanation: explanation,
			Payload: json.RawMessage(payload), ChangeKind: problems.ChangeMajor, CreatedBy: actor, CreatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *collectFixture) create(ctx context.Context, owner domain.ID, img images.Image) (problems.View, error) {
	return f.probs.Create(ctx, domain.Actor{Kind: domain.ActorHuman, UserID: owner}, problems.CreateInput{
		Type: problems.TypeOpen, Prompt: "q " + shows(img), Payload: json.RawMessage(`{"reference_answer":"r"}`)})
}

func runImageCollect(t *testing.T, newStore NewStore) {
	ctx := t.Context()

	t.Run("rows that can be collected", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		r := f.s.Images()
		at := collectStart
		row := func(owner domain.ID, hash byte, state images.State, since time.Time) domain.ID {
			id := f.ids.New()
			i := images.Image{ID: id, OwnerID: owner, SHA256: string(slices.Repeat([]byte{hash}, 64)),
				MediaType: "image/png", Bytes: 1, Width: 1, Height: 1, Frames: 1, State: state,
				UnreferencedSince: since, CreatedBy: domain.Actor{Kind: domain.ActorHuman, UserID: owner}, CreatedAt: t0}
			if err := r.Insert(ctx, owner, i); err != nil {
				t.Fatal(err)
			}
			return id
		}
		old := row(f.ada, 'a', images.StateReady, at)
		row(f.ada, 'b', images.StateReady, at.Add(time.Second))
		pending := row(f.ada, 'c', images.StatePending, at.Add(time.Hour))
		row(f.ada, 'd', images.StatePending, at.Add(time.Hour+time.Second))
		late := row(f.ada, 'e', images.StateDeleting, at.Add(time.Minute))
		early := row(f.ada, 'f', images.StateDeleting, at)
		used := row(f.ada, '1', images.StateReady, at)
		theirs := row(f.bob, '2', images.StateReady, at)
		p, err := f.create(ctx, f.ada, images.Image{ID: used})
		if err != nil {
			t.Fatal(err)
		}

		list := func(limit int) []domain.ID {
			got, err := r.ListUnused(ctx, f.ada, at, at.Add(time.Hour), limit)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		if got, want := list(10), []domain.ID{old, pending}; !slices.Equal(got, want) {
			t.Fatalf("unused = %v, want %v", got, want)
		}
		if got := list(1); !slices.Equal(got, []domain.ID{old}) {
			t.Fatalf("unused, limited = %v", got)
		}
		deleting := func() []domain.ID {
			got, err := r.ListDeleting(ctx, f.ada, 10)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		if got, want := deleting(), []domain.ID{early, late}; !slices.Equal(got, want) {
			t.Fatalf("deleting = %v, want %v", got, want)
		}
		err = f.s.WithTx(ctx, func(tx store.Store) error {
			all := []domain.ID{old, used, theirs, pending}
			if err := tx.Images().Lock(ctx, f.ada, all); err != nil {
				return err
			}
			return tx.Images().MarkDeleting(ctx, f.ada, []domain.ID{old, used, theirs}, at.Add(time.Hour))
		})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := deleting(), []domain.ID{early, late, old}; !slices.Equal(got, want) {
			t.Fatalf("deleting after marking = %v, want %v (not the referenced or another's)", got, want)
		}
		// Only the owner's deleting rows go.
		for _, err := range []error{
			r.DeleteRow(ctx, f.bob, old), r.DeleteRow(ctx, f.ada, used), r.DeleteRow(ctx, f.ada, theirs),
			r.DeleteRow(ctx, f.ada, f.ids.New()),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
		if got := deleting(); len(got) != 3 {
			t.Fatalf("deleting = %v", got)
		}
		for _, o := range []struct{ owner, id domain.ID }{{f.ada, used}, {f.bob, theirs}} {
			if _, err := r.Get(ctx, o.owner, o.id); err != nil {
				t.Errorf("row %v: %v", o.id, err)
			}
		}
		if err := r.DeleteRow(ctx, f.ada, old); err != nil {
			t.Fatal(err)
		}
		if _, err := r.Get(ctx, f.ada, old); !errors.Is(err, images.ErrNotFound) {
			t.Errorf("deleted row: %v", err)
		}

		// The versions whose text may show an image, in pages.
		f.unrecorded(t, f.ada, problems.TypeMCQ, "plain", "", `{}`)
		f.unrecorded(t, f.bob, problems.TypeOpen, "theirs", "", `{}`)
		explained := f.unrecorded(t, f.ada, problems.TypeMCQ, "q", "![x](y)", `{}`)
		var got []domain.ID
		for after, v := domain.Nil, 0; ; {
			page, err := f.s.Problems().ListImageTexts(ctx, f.ada, after, v, 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			after, v = page[0].ProblemID, page[0].Version
			got = append(got, after)
		}
		if want := []domain.ID{p.ID, explained}; !slices.Equal(got, want) {
			t.Fatalf("texts of %v, want %v", got, want)
		}
	})

	t.Run("goes after the grace period and not before", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		unused, used := f.upload(t, f.ada, 1), f.upload(t, f.ada, 2)
		released := f.upload(t, f.ada, 3)
		theirs := f.upload(t, f.bob, 1)
		if _, err := f.create(ctx, f.ada, used); err != nil {
			t.Fatal(err)
		}
		p, err := f.create(ctx, f.ada, released)
		if err != nil {
			t.Fatal(err)
		}
		f.clock.Advance(images.UnreferencedGrace - time.Second)
		f.collect(t)
		f.kept(t, "an image in its grace period", unused, used, released, theirs)
		if err := f.probs.Delete(ctx, f.ada, p.ID, p.ETag()); err != nil {
			t.Fatal(err)
		}
		f.clock.Advance(time.Second)
		if got := f.collect(t); got.Marked != 2 || got.Deleted != 2 {
			t.Errorf("stats = %+v", got)
		}
		f.gone(t, "an unreferenced image", unused, theirs)
		f.kept(t, "a referenced or just released image", used, released)
		f.clock.Advance(images.UnreferencedGrace - 2*time.Second)
		f.collect(t)
		f.kept(t, "a released image in its grace period", released)
		f.clock.Advance(2 * time.Second)
		f.collect(t)
		f.gone(t, "a released image", released)
		f.kept(t, "a referenced image", used)
	})

	t.Run("references that were never recorded", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		var imgs []images.Image
		for i := range 7 {
			imgs = append(imgs, f.upload(t, f.ada, uint64(i+1)))
		}
		prompt, explained, answer, archived, inCode, deleted, others := imgs[0], imgs[1], imgs[2], imgs[3], imgs[4], imgs[5], imgs[6]
		a := f.unrecorded(t, f.ada, problems.TypeMCQ, shows(prompt)+" "+shows(prompt), "", `{}`)
		f.unrecorded(t, f.ada, problems.TypeCloze, "{{a}}", "![r][r]\n\n[r]: IMAGE:"+explained.ID.String(), `{}`)
		f.unrecorded(t, f.ada, problems.TypeOpen, "q", "", `{"reference_answer":"`+shows(answer)+`"}`)
		old := f.unrecorded(t, f.ada, problems.TypeMCQ, shows(archived), "", `{}`)
		if err := f.s.Problems().SetStatus(ctx, f.ada, old, problems.StatusArchived, t0); err != nil {
			t.Fatal(err)
		}
		f.unrecorded(t, f.ada, problems.TypeMCQ, "`"+shows(inCode)+"`", "", `{}`)
		gone := f.unrecorded(t, f.ada, problems.TypeMCQ, shows(deleted), "", `{}`)
		if err := f.s.Problems().SoftDelete(ctx, f.ada, gone, t0); err != nil {
			t.Fatal(err)
		}
		f.unrecorded(t, f.bob, problems.TypeMCQ, shows(others), "", `{}`)

		f.clock.Advance(images.UnreferencedGrace)
		got := f.collect(t)
		f.kept(t, "an image a problem shows", prompt, explained, answer, archived)
		f.gone(t, "an image nothing of its owner shows", inCode, deleted, others)
		if got.Recorded != 4 {
			t.Errorf("recorded = %d, want 4", got.Recorded)
		}
		if refs, err := f.s.Images().Refs(ctx, f.ada, a); err != nil || len(refs) != 1 || refs[0].ImageID != prompt.ID {
			t.Errorf("refs = %v, %v", refs, err)
		}
		// Recorded references are released like any other.
		p, err := f.probs.Get(ctx, f.ada, a)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.probs.Delete(ctx, f.ada, a, p.ETag()); err != nil {
			t.Fatal(err)
		}
		f.collect(t)
		f.kept(t, "a just released image", prompt)
		f.clock.Advance(images.UnreferencedGrace)
		f.collect(t)
		f.gone(t, "a released image", prompt)
	})

	t.Run("a doubtful owner keeps everything and does not stop others", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		mine, theirs := f.upload(t, f.ada, 1), f.upload(t, f.bob, 2)
		f.unrecorded(t, f.ada, problems.TypeOpen, "q", "", `{"reference_answer":5}`)
		f.clock.Advance(images.UnreferencedGrace)
		stats, err := f.collector().Collect(ctx)
		if err == nil || stats.FailedOwners != 1 {
			t.Fatalf("stats = %+v, %v; want one failed owner", stats, err)
		}
		f.kept(t, "an image of an owner whose text cannot be read", mine)
		f.gone(t, "another owner's unused image", theirs)
	})

	t.Run("pending rows go an hour after the latest attempt", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		f.bucket.put = func(string) error { return errors.New("down") }
		file := testimage.PNG(8, 8, 1)
		actor := domain.Actor{Kind: domain.ActorHuman, UserID: f.ada}
		upload := func() {
			if _, _, err := f.images.Upload(ctx, actor, file); err == nil {
				t.Fatal("upload succeeded")
			}
		}
		rows := func() int64 {
			n, err := f.s.Images().Usage(ctx, f.ada)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		upload()
		f.clock.Advance(50 * time.Minute)
		upload() // a retry
		f.clock.Advance(images.PendingGrace - time.Second)
		if f.collect(t); rows() == 0 {
			t.Fatal("collected within an hour of the latest attempt")
		}
		f.clock.Advance(time.Second)
		// Nothing was written, and a missing file counts as deleted.
		if got := f.collect(t); got.Deleted != 1 || rows() != 0 {
			t.Fatalf("stats = %+v, %d bytes left", got, rows())
		}
	})

	t.Run("an upload still writing keeps its file", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		f.bucket.put = func(string) error {
			// As long as a write can take, and then some.
			f.clock.Advance(10 * bucket.WriteTimeout)
			f.collect(t)
			return nil
		}
		img := f.upload(t, f.ada, 1)
		f.kept(t, "an image being uploaded", img)
	})

	t.Run("a failed delete is retried and holds nothing", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		bad, good := f.upload(t, f.ada, 1), f.upload(t, f.ada, 2)
		theirs := f.upload(t, f.bob, 3)
		var fail sync.Map
		fail.Store(bad.Key(), true)
		f.bucket.del = func(key string) error {
			if _, ok := fail.Load(key); ok {
				return errors.New("unavailable")
			}
			return nil
		}
		f.clock.Advance(images.UnreferencedGrace)
		stats, err := f.collector().Collect(ctx)
		if err == nil || stats.Deleted != 2 || stats.Failed != 1 {
			t.Fatalf("stats = %+v, %v", stats, err)
		}
		f.gone(t, "other images", good, theirs)
		if f.state(t, bad) != images.StateDeleting || !f.bucket.has(bad.Key()) {
			t.Fatalf("the failed image is %q", f.state(t, bad))
		}
		// An image being deleted is not reused, and cannot be referenced.
		again := f.upload(t, f.ada, 1)
		if again.ID == bad.ID {
			t.Fatal("a deleting image was reused")
		}
		wantUnknown(t, second(f.create(ctx, f.ada, bad)))
		fail.Delete(bad.Key())
		f.collect(t)
		f.gone(t, "the retried image", bad)
		f.kept(t, "the new upload", again)
	})

	t.Run("nothing is locked during a bucket call", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		img := f.upload(t, f.ada, 1)
		var again images.Image
		var refused error
		called := false
		f.bucket.del = func(string) error {
			called = true
			// Each of these writes would block if collection held a lock.
			again = f.upload(t, f.ada, 1)
			_, refused = f.create(ctx, f.ada, img)
			return nil
		}
		f.clock.Advance(images.UnreferencedGrace)
		f.collect(t)
		if !called || again.ID == img.ID {
			t.Fatalf("called %v, new upload %v of %v", called, again.ID, img.ID)
		}
		wantUnknown(t, refused)
		f.gone(t, "the old image", img)
		f.kept(t, "the new one", again)
	})

	t.Run("no bucket pauses collection", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		img := f.upload(t, f.ada, 1)
		f.clock.Advance(images.UnreferencedGrace)
		c := images.NewCollector(store.ImageCollection(f.s), nil, f.clock, slog.New(slog.DiscardHandler))
		if stats, err := c.Collect(ctx); err != nil || stats != (images.CollectStats{}) {
			t.Fatalf("stats = %+v, %v", stats, err)
		}
		f.kept(t, "an image with no bucket configured", img)
	})

	t.Run("a NUL before the image does not hide it", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		img := f.upload(t, f.ada, 1)
		id, actor := f.ids.New(), domain.Actor{Kind: domain.ActorHuman, UserID: f.ada}
		err := f.s.Problems().Create(ctx, f.ada,
			problems.Problem{ID: id, OwnerID: f.ada, Status: problems.StatusDraft, CurrentVersion: 1,
				CreatedBy: actor, CreatedAt: t0, UpdatedAt: t0},
			problems.Version{ProblemID: id, Version: 1, Type: problems.TypeMCQ, Prompt: "x\x00 " + shows(img),
				Payload: json.RawMessage(`{}`), ChangeKind: problems.ChangeMajor, CreatedBy: actor, CreatedAt: t0})
		if err != nil {
			t.Skipf("this database does not store NUL: %v", err)
		}
		f.clock.Advance(images.UnreferencedGrace)
		f.collect(t)
		f.kept(t, "an image shown after a NUL", img)
	})

	t.Run("an owner whose text changed during the read is left for later", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		shown, unused := f.upload(t, f.ada, 1), f.upload(t, f.ada, 2)
		gone := f.unrecorded(t, f.ada, problems.TypeMCQ, "no image ![x](y)", "", `{}`)
		for _, c := range []struct {
			name   string
			change func()
		}{
			// Written without its reference, between the read and the lock.
			{"a new version", func() { f.unrecorded(t, f.ada, problems.TypeMCQ, shows(shown), "", `{}`) }},
			{"a deletion", func() {
				if err := f.s.Problems().SoftDelete(ctx, f.ada, gone, t0); err != nil {
					t.Fatal(err)
				}
			}},
		} {
			name, change := c.name, c.change
			f.clock.Advance(images.UnreferencedGrace)
			hook := &hookStore{Store: f.s, before: change}
			c := images.NewCollector(store.ImageCollection(hook), f.bucket, f.clock, slog.New(slog.DiscardHandler))
			if stats, err := c.Collect(ctx); err != nil || stats.Marked != 0 || stats.Recorded != 0 {
				t.Fatalf("%s: stats = %+v, %v; want nothing marked", name, stats, err)
			}
			f.kept(t, name, unused)
		}
		f.collect(t)
		f.kept(t, "the image the new version shows", shown)
		f.gone(t, "the unused image", unused)
	})

	t.Run("the write transaction is short with many versions", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		img := f.upload(t, f.ada, 1)
		const versions = 6000
		actor := domain.Actor{Kind: domain.ActorHuman, UserID: f.ada}
		payload := json.RawMessage(`{"reference_answer":"` + strings.Repeat("word ", 200) + `"}`)
		err := f.s.WithTx(ctx, func(tx store.Store) error {
			for range versions {
				id := f.ids.New()
				if err := tx.Problems().Create(ctx, f.ada,
					problems.Problem{ID: id, OwnerID: f.ada, Status: problems.StatusDraft, CurrentVersion: 1,
						CreatedBy: actor, CreatedAt: t0, UpdatedAt: t0},
					problems.Version{ProblemID: id, Version: 1, Type: problems.TypeOpen, Prompt: "q", Payload: payload,
						ChangeKind: problems.ChangeMajor, CreatedBy: actor, CreatedAt: t0}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		f.clock.Advance(images.UnreferencedGrace)
		hook := &hookStore{Store: f.s}
		c := images.NewCollector(store.ImageCollection(hook), f.bucket, f.clock, slog.New(slog.DiscardHandler))
		start := time.Now()
		if _, err := c.Collect(ctx); err != nil {
			t.Fatal(err)
		}
		t.Logf("whole run: %v", time.Since(start))
		f.gone(t, "the unused image", img)
		// Far above what it takes, for a slow machine; reading every version
		// again under the lock takes longer.
		t.Logf("longest write transaction: %v", hook.longest)
		if hook.longest > time.Second {
			t.Errorf("the write transaction was held for %v", hook.longest)
		}
	})

	t.Run("an unreadable version names its owner and problem", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		f.upload(t, f.ada, 1)
		bad := f.unrecorded(t, f.ada, problems.TypeOpen, "q", "", `{"reference_answer":5}`)
		f.clock.Advance(images.UnreferencedGrace)
		var logs bytes.Buffer
		c := images.NewCollector(store.ImageCollection(f.s), f.bucket, f.clock, slog.New(slog.NewTextHandler(&logs, nil)))
		if _, err := c.Collect(ctx); err == nil {
			t.Fatal("no error")
		}
		for _, id := range []domain.ID{f.ada, bad} {
			if !strings.Contains(logs.String(), id.String()) {
				t.Errorf("%s is not in the log:\n%s", id, logs.String())
			}
		}
	})

	t.Run("a panic stops neither other owners nor later runs", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		mine, theirs := f.upload(t, f.ada, 1), f.upload(t, f.bob, 2)
		f.clock.Advance(images.UnreferencedGrace)
		var logs bytes.Buffer
		// The first owner's transaction panics.
		var panicked bool
		hook := &hookStore{Store: f.s, before: func() {
			if !panicked {
				panicked = true
				panic("boom")
			}
		}}
		c := images.NewCollector(store.ImageCollection(hook), f.bucket, f.clock, slog.New(slog.NewTextHandler(&logs, nil)))
		stats, err := c.Collect(ctx)
		if err == nil || stats.FailedOwners != 1 {
			t.Fatalf("stats = %+v, %v; want one failed owner", stats, err)
		}
		f.kept(t, "the image of the owner that panicked", mine)
		f.gone(t, "another owner's image", theirs)
		for _, want := range []string{"image collection panic", "boom", f.ada.String()} {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("%q is not in the log:\n%s", want, logs.String())
			}
		}
		if _, err := c.Collect(ctx); err != nil {
			t.Fatal(err)
		}
		f.gone(t, "the image, on the next run", mine)

		// A delete that panics is that image's failure.
		bad, good := f.upload(t, f.ada, 3), f.upload(t, f.ada, 4)
		f.bucket.del = func(key string) error {
			if key == bad.Key() {
				panic("boom")
			}
			return nil
		}
		f.clock.Advance(images.UnreferencedGrace)
		stats, err = c.Collect(ctx)
		if err == nil || stats.Failed != 1 || stats.Deleted != 1 {
			t.Fatalf("stats = %+v, %v; want one failed image", stats, err)
		}
		f.gone(t, "the other image", good)
		f.bucket.del = nil
		f.collect(t)
		f.gone(t, "the retried image", bad)
	})

	t.Run("Run goes on after a panic outside any owner", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		img := f.upload(t, f.ada, 1)
		f.clock.Advance(images.UnreferencedGrace)
		hook := &hookStore{Store: f.s}
		var calls atomic.Int32
		hook.users = func() {
			if calls.Add(1) == 1 {
				panic("boom")
			}
		}
		c := images.NewCollector(store.ImageCollection(hook), f.bucket, f.clock, slog.New(slog.DiscardHandler))
		run, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			c.Run(run, time.Millisecond)
		}()
		defer func() {
			stop()
			<-done
		}()
		for deadline := time.Now().Add(30 * time.Second); f.bucket.has(img.Key()); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("collection ended with the panic")
			}
		}
	})

	t.Run("missing references are recorded a limited number at a time", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		first, second := f.upload(t, f.ada, 1), f.upload(t, f.ada, 2)
		err := f.s.WithTx(ctx, func(tx store.Store) error {
			g := *f
			g.s = tx
			for range 501 {
				g.unrecorded(t, f.ada, problems.TypeMCQ, shows(first), "", `{}`)
			}
			g.unrecorded(t, f.ada, problems.TypeMCQ, shows(second), "", `{}`)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		f.clock.Advance(images.UnreferencedGrace)
		if got := f.collect(t); got.Recorded != 500 || got.Marked != 0 {
			t.Errorf("first run: %+v", got)
		}
		if got := f.collect(t); got.Recorded != 1 || got.Marked != 0 {
			t.Errorf("second run: %+v", got)
		}
		f.kept(t, "images that problems show", first, second)
	})

	// Every round starts collection together with what it races against. These
	// run off the test's goroutine, so they report with t.Error.
	collect := func(t *testing.T, c *images.Collector) {
		t.Helper()
		if _, err := c.Collect(ctx); err != nil {
			t.Error(err)
		}
	}
	const rounds, each = 4, 8
	race := func(fns ...func()) {
		var wg sync.WaitGroup
		start := make(chan struct{})
		for _, fn := range fns {
			wg.Go(func() {
				<-start
				fn()
			})
		}
		close(start)
		wg.Wait()
	}
	batch := func(t *testing.T, f *collectFixture, round int) []images.Image {
		t.Helper()
		var out []images.Image
		for i := range each {
			out = append(out, f.upload(t, f.ada, uint64(round*each+i+1)))
		}
		return out
	}

	t.Run("a reference racing collection wins or is refused", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		for round := range rounds {
			imgs := batch(t, f, round)
			f.clock.Advance(images.UnreferencedGrace)
			errs := make([]error, len(imgs))
			fns := []func(){func() { collect(t, f.collector()) }}
			for i, img := range imgs {
				fns = append(fns, func() { _, errs[i] = f.create(ctx, f.ada, img) })
			}
			race(fns...)
			for i, img := range imgs {
				if errs[i] == nil {
					f.kept(t, "a referenced image", img)
				} else {
					wantUnknown(t, errs[i])
					f.gone(t, "a refused image", img)
				}
			}
		}
	})

	t.Run("a repeat upload racing collection keeps its file", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		for round := range rounds {
			imgs := batch(t, f, round)
			f.clock.Advance(images.UnreferencedGrace)
			again := make([]images.Image, len(imgs))
			fns := []func(){func() { collect(t, f.collector()) }}
			for i := range imgs {
				fns = append(fns, func() {
					var err error
					again[i], _, err = f.images.Upload(ctx, domain.Actor{Kind: domain.ActorHuman, UserID: f.ada},
						testimage.PNG(8, 8, uint64(round*each+i+1)))
					if err != nil {
						t.Error(err)
					}
				})
			}
			race(fns...)
			for i, img := range again {
				f.kept(t, "a repeated upload", img)
				if img.ID != imgs[i].ID {
					f.gone(t, "the replaced image", imgs[i])
				}
			}
		}
	})

	t.Run("two collectors share a database", func(t *testing.T) {
		f := newCollectFixture(t, newStore)
		for round := range rounds {
			imgs := batch(t, f, round)
			f.clock.Advance(images.UnreferencedGrace)
			one, two := f.collector(), f.collector()
			race(func() { collect(t, one) }, func() { collect(t, two) })
			f.gone(t, "an unused image", imgs...)
		}
	})
}

// hookStore runs before ahead of each write transaction and times the longest.
type hookStore struct {
	store.Store
	before  func()
	users   func()
	longest time.Duration
}

func (s *hookStore) Users() auth.UserRepo {
	if s.users != nil {
		s.users()
	}
	return s.Store.Users()
}

func (s *hookStore) WithTx(ctx context.Context, fn func(store.Store) error) error {
	if s.before != nil {
		s.before()
	}
	var held time.Duration
	err := s.Store.WithTx(ctx, func(tx store.Store) error {
		// From inside, so that waiting for the writer is not counted.
		start := time.Now()
		defer func() { held = time.Since(start) }()
		return fn(tx)
	})
	s.longest = max(s.longest, held)
	return err
}

func second(_ problems.View, err error) error { return err }

// wantUnknown asserts the 422 of a reference to an image that cannot be used.
func wantUnknown(t *testing.T, err error) {
	t.Helper()
	var p *platform.Problem
	if !errors.As(err, &p) || p.Status != http.StatusUnprocessableEntity {
		t.Errorf("error = %v, want a 422", err)
	}
}
