// SPDX-License-Identifier: Apache-2.0

package storetest

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

// nullBucket accepts every write.
type nullBucket struct{ bucket.Bucket }

func (nullBucket) Put(context.Context, string, []byte, string) error { return nil }

func runImages(t *testing.T, newStore NewStore) {
	ctx := t.Context()
	ids := domain.NewIDGenerator(domain.SystemClock{})

	img := func(owner domain.ID, hash string, state images.State, size int64) images.Image {
		return images.Image{
			ID: ids.New(), OwnerID: owner, SHA256: strings.Repeat(hash, 64), MediaType: "image/png", Bytes: size,
			Width: 3, Height: 2, Orientation: 6, Frames: 1, State: state, UnreferencedSince: t0,
			CreatedBy: domain.Actor{Kind: domain.ActorAgent, UserID: owner, ClientID: "curator"}, CreatedAt: t0,
		}
	}
	setup := func(t *testing.T) (store.Store, domain.ID, domain.ID) {
		t.Helper()
		s, _ := newStore(t)
		a, b := newUser(ids, "ada"), newUser(ids, "bob")
		for _, err := range []error{s.Users().Create(ctx, a), s.Users().Create(ctx, b)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		return s, a.ID, b.ID
	}
	insert := func(t *testing.T, s store.Store, i images.Image) {
		t.Helper()
		if err := s.Images().Insert(ctx, i.OwnerID, i); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("rows round trip and are scoped to their owner", func(t *testing.T) {
		s, ada, bob := setup(t)
		want := img(ada, "a", images.StatePending, 10)
		insert(t, s, want)
		got, err := s.Images().Get(ctx, ada, want.ID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("get = %+v, %v; want %+v", got, err, want)
		}
		if byHash, err := s.Images().GetByHash(ctx, ada, want.SHA256); err != nil || byHash.ID != want.ID {
			t.Fatalf("by hash = %v, %v", byHash.ID, err)
		}
		_, getErr := s.Images().Get(ctx, bob, want.ID)
		_, hashErr := s.Images().GetByHash(ctx, bob, want.SHA256)
		for what, err := range map[string]error{
			"get": getErr, "by hash": hashErr,
			"touch":      s.Images().Touch(ctx, bob, want.ID, t0),
			"mark ready": s.Images().MarkReady(ctx, bob, want.ID),
		} {
			if !errors.Is(err, images.ErrNotFound) {
				t.Errorf("%s by another user: %v, want ErrNotFound", what, err)
			}
		}
		if n, err := s.Images().Usage(ctx, bob); err != nil || n != 0 {
			t.Errorf("other user's usage = %d, %v", n, err)
		}
		if err := s.Images().Insert(ctx, bob, img(ada, "b", images.StateReady, 1)); err == nil {
			t.Error("inserted a row for another owner")
		}
		if err := s.Images().Insert(ctx, ids.New(), img(ids.New(), "c", images.StateReady, 1)); err == nil {
			t.Error("inserted a row for a user who does not exist")
		}
	})

	t.Run("lookup returns the owner's ready images only", func(t *testing.T) {
		s, ada, bob := setup(t)
		ready, pending := img(ada, "a", images.StateReady, 1), img(ada, "b", images.StatePending, 1)
		deleting, theirs := img(ada, "c", images.StateDeleting, 1), img(bob, "d", images.StateReady, 1)
		for _, i := range []images.Image{ready, pending, deleting, theirs} {
			insert(t, s, i)
		}
		// More IDs than one statement names.
		asked := []domain.ID{ready.ID, pending.ID, deleting.ID, theirs.ID}
		for range 2000 {
			asked = append(asked, ids.New())
		}
		last := img(ada, "e", images.StateReady, 1)
		insert(t, s, last)
		asked = append(asked, last.ID)
		got, err := s.Images().Lookup(ctx, ada, asked)
		if err != nil || len(got) != 2 {
			t.Fatalf("lookup = %d images, %v; want 2", len(got), err)
		}
		slices.SortFunc(got, func(a, b images.Image) int { return strings.Compare(a.ID.String(), b.ID.String()) })
		if !reflect.DeepEqual(got, []images.Image{ready, last}) {
			t.Errorf("lookup = %+v", got)
		}
		if got, err := s.Images().Lookup(ctx, ada, nil); err != nil || len(got) != 0 {
			t.Errorf("lookup of nothing = %v, %v", got, err)
		}
	})

	t.Run("touch and mark ready", func(t *testing.T) {
		s, ada, _ := setup(t)
		i := img(ada, "a", images.StatePending, 10)
		insert(t, s, i)
		later := t0.Add(time.Hour)
		if err := s.Images().Touch(ctx, ada, i.ID, later); err != nil {
			t.Fatal(err)
		}
		for range 2 { // ready stays ready
			if err := s.Images().MarkReady(ctx, ada, i.ID); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.Images().Get(ctx, ada, i.ID)
		if err != nil || got.State != images.StateReady || !got.UnreferencedSince.Equal(later) || !got.CreatedAt.Equal(t0) {
			t.Fatalf("after = %+v, %v", got, err)
		}
		gone := img(ada, "b", images.StateDeleting, 1)
		insert(t, s, gone)
		if err := s.Images().MarkReady(ctx, ada, gone.ID); !errors.Is(err, images.ErrNotFound) {
			t.Errorf("mark a deleting image ready: %v", err)
		}
	})

	t.Run("one live image per owner and hash, deleting ones aside", func(t *testing.T) {
		s, ada, bob := setup(t)
		gone := img(ada, "a", images.StateDeleting, 5)
		insert(t, s, gone)
		if _, err := s.Images().GetByHash(ctx, ada, gone.SHA256); !errors.Is(err, images.ErrNotFound) {
			t.Fatalf("by hash found a deleting image: %v", err)
		}
		insert(t, s, img(ada, "a", images.StateDeleting, 5)) // two deletions can be in flight
		live := img(ada, "a", images.StatePending, 7)
		insert(t, s, live)
		if got, err := s.Images().GetByHash(ctx, ada, live.SHA256); err != nil || got.ID != live.ID {
			t.Fatalf("by hash = %v, %v; want the live image", got.ID, err)
		}
		if err := s.Images().Insert(ctx, ada, img(ada, "a", images.StateReady, 7)); err == nil {
			t.Error("a second live image with the same hash was accepted")
		}
		insert(t, s, img(bob, "a", images.StateReady, 7))
		// Every row counts, whatever its state.
		if n, err := s.Images().Usage(ctx, ada); err != nil || n != 17 {
			t.Errorf("usage = %d, %v; want 17", n, err)
		}
	})

	t.Run("lists ready images in ID order", func(t *testing.T) {
		s, ada, bob := setup(t)
		var want []domain.ID
		for _, h := range []string{"1", "2", "3"} {
			i := img(ada, h, images.StateReady, 1)
			insert(t, s, i)
			want = append(want, i.ID)
		}
		insert(t, s, img(ada, "4", images.StatePending, 1))
		insert(t, s, img(ada, "5", images.StateDeleting, 1))
		insert(t, s, img(bob, "6", images.StateReady, 1))
		var got []domain.ID
		for after := domain.Nil; ; {
			page, err := s.Images().ListReady(ctx, ada, after, 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(page) == 0 {
				break
			}
			for _, i := range page {
				got = append(got, i.ID)
			}
			after = got[len(got)-1]
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("listed %v, want %v", got, want)
		}
	})

	upload := func(s store.Store, quota int64) *images.Service {
		return images.NewService(s.Images(), store.ImagesTx(s), domain.SystemClock{}, ids,
			images.Options{Bucket: nullBucket{}, MaxBytes: 1 << 20, QuotaBytes: quota})
	}
	// parallel runs n uploads at once and returns their results.
	parallel := func(t *testing.T, svc *images.Service, owner domain.ID, n int, data func(int) []byte) (ok []images.Image, refused int) {
		t.Helper()
		var (
			mu    sync.Mutex
			wg    sync.WaitGroup
			start = make(chan struct{})
		)
		for i := range n {
			file := data(i)
			wg.Go(func() {
				<-start
				img, _, err := svc.Upload(ctx, domain.Actor{Kind: domain.ActorHuman, UserID: owner}, file)
				mu.Lock()
				defer mu.Unlock()
				var p *platform.Problem
				switch {
				case err == nil:
					ok = append(ok, img)
				case errors.As(err, &p) && p.Type == platform.TypeQuotaExceeded:
					refused++
				default:
					t.Errorf("upload: %v", err)
				}
			})
		}
		close(start)
		wg.Wait()
		return ok, refused
	}

	t.Run("parallel uploads cannot exceed the quota", func(t *testing.T) {
		s, _, _ := setup(t)
		size := int64(len(testimage.PNG(16, 16, 0)))
		quota := 2*size + size/2
		for round := range 3 {
			u := newUser(ids, "racer")
			if err := s.Users().Create(ctx, u); err != nil {
				t.Fatal(err)
			}
			ok, refused := parallel(t, upload(s, quota), u.ID, 8, func(i int) []byte {
				return testimage.PNG(16, 16, uint64(round*100+i+1))
			})
			used, err := s.Images().Usage(ctx, u.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(ok) != 2 || refused != 6 || used != 2*size {
				t.Fatalf("round %d: %d stored, %d refused, %d bytes used; want 2, 6, %d", round, len(ok), refused, used, 2*size)
			}
		}
	})

	t.Run("parallel uploads of one file make one image", func(t *testing.T) {
		s, ada, _ := setup(t)
		file := testimage.PNG(16, 16, 7)
		// The quota holds exactly one copy, so repeats are not counted again.
		ok, refused := parallel(t, upload(s, int64(len(file))), ada, 8, func(int) []byte { return file })
		if len(ok) != 8 || refused != 0 {
			t.Fatalf("%d stored, %d refused", len(ok), refused)
		}
		for _, i := range ok {
			if i.ID != ok[0].ID || i.State != images.StateReady {
				t.Fatalf("image = %v %s, want %v ready", i.ID, i.State, ok[0].ID)
			}
		}
		if used, err := s.Images().Usage(ctx, ada); err != nil || used != int64(len(file)) {
			t.Fatalf("usage = %d, %v", used, err)
		}
	})
}
