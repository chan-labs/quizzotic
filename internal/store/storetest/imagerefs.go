// SPDX-License-Identifier: Apache-2.0

package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/store"
)

func runImageRefs(t *testing.T, newStore NewStore) {
	ctx := t.Context()
	ids := domain.NewIDGenerator(domain.SystemClock{})

	type fx struct {
		s        store.Store
		ada, bob domain.ID
		probs    *problems.Service
	}
	setup := func(t *testing.T) fx {
		t.Helper()
		s, _ := newStore(t)
		a, b := newUser(ids, "ada"), newUser(ids, "bob")
		for _, err := range []error{s.Users().Create(ctx, a), s.Users().Create(ctx, b)} {
			if err != nil {
				t.Fatal(err)
			}
		}
		return fx{s, a.ID, b.ID, problems.NewService(s.Problems(), store.ProblemsTx(s), domain.SystemClock{}, ids)}
	}
	n := 0
	image := func(t *testing.T, f fx, owner domain.ID, state images.State) domain.ID {
		t.Helper()
		n++
		hash := strings.Repeat("0", 60) + string([]byte{'a' + byte(n/26), 'a' + byte(n%26), 'x', 'x'})
		i := images.Image{ID: ids.New(), OwnerID: owner, SHA256: hash, MediaType: "image/png", Bytes: 1,
			Width: 1, Height: 1, Frames: 1, State: state, UnreferencedSince: t0,
			CreatedBy: domain.Actor{Kind: domain.ActorHuman, UserID: owner}, CreatedAt: t0}
		if err := f.s.Images().Insert(ctx, owner, i); err != nil {
			t.Fatal(err)
		}
		return i.ID
	}
	create := func(f fx, owner domain.ID, imgs ...domain.ID) (problems.View, error) {
		var prompt strings.Builder
		prompt.WriteString("q")
		for _, id := range imgs {
			prompt.WriteString(" ![a](image:" + id.String() + ")")
		}
		return f.probs.Create(ctx, domain.Actor{Kind: domain.ActorHuman, UserID: owner},
			problems.CreateInput{Type: problems.TypeOpen, Prompt: prompt.String(),
				Payload: json.RawMessage(`{"reference_answer":"r"}`)})
	}
	mustCreate := func(t *testing.T, f fx, owner domain.ID, imgs ...domain.ID) problems.View {
		t.Helper()
		v, err := create(f, owner, imgs...)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	since := func(t *testing.T, f fx, id domain.ID) time.Time {
		t.Helper()
		i, err := f.s.Images().Get(ctx, f.ada, id)
		if err != nil {
			t.Fatal(err)
		}
		return i.UnreferencedSince
	}

	t.Run("only the owner's ready images are locked", func(t *testing.T) {
		f := setup(t)
		ready, ready2 := image(t, f, f.ada, images.StateReady), image(t, f, f.ada, images.StateReady)
		asked := []domain.ID{ready2, image(t, f, f.ada, images.StatePending), image(t, f, f.ada, images.StateDeleting),
			image(t, f, f.bob, images.StateReady), ids.New(), ready, ready}
		err := f.s.WithTx(ctx, func(tx store.Store) error {
			got, err := tx.Images().LockReady(ctx, f.ada, asked)
			if want := []domain.ID{ready, ready2}; err == nil && !slices.Equal(got, want) {
				t.Errorf("ready = %v, want %v", got, want)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("references are scoped to their owner", func(t *testing.T) {
		f := setup(t)
		img := image(t, f, f.ada, images.StateReady)
		p := mustCreate(t, f, f.ada, img)
		theirs := mustCreate(t, f, f.bob)
		want := []images.Ref{{ImageID: img, ProblemID: p.ID, Version: 1}}
		if got, err := f.s.Images().Refs(ctx, f.ada, p.ID); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("refs = %v, %v; want %v", got, err, want)
		}
		if got, err := f.s.Images().Refs(ctx, f.bob, p.ID); err != nil || len(got) != 0 {
			t.Errorf("another user's refs = %v, %v", got, err)
		}
		for what, err := range map[string]error{
			"their image":   f.s.Images().AddRefs(ctx, f.bob, theirs.ID, 1, []domain.ID{img}),
			"their problem": f.s.Images().AddRefs(ctx, f.ada, theirs.ID, 1, []domain.ID{img}),
		} {
			if !errors.Is(err, images.ErrNotFound) {
				t.Errorf("%s: %v, want ErrNotFound", what, err)
			}
		}
		if err := f.s.Images().ReleaseRefs(ctx, f.bob, p.ID, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got, _ := f.s.Images().Refs(ctx, f.ada, p.ID); len(got) != 1 || !since(t, f, img).Equal(t0) {
			t.Errorf("another user released the reference: %v", got)
		}
		if err := f.s.Images().ReleaseRefs(ctx, f.ada, p.ID, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if got, _ := f.s.Images().Refs(ctx, f.ada, p.ID); len(got) != 0 || !since(t, f, img).Equal(t0.Add(time.Hour)) {
			t.Errorf("released: refs %v, since %v", got, since(t, f, img))
		}
	})

	// Collection will mark a row deleting under this lock, so a save must wait
	// for it and then see the new state.
	t.Run("a save waits for a lock on the image", func(t *testing.T) {
		f := setup(t)
		img := image(t, f, f.ada, images.StateReady)
		locked, release := make(chan struct{}), make(chan struct{})
		holder := make(chan error, 1)
		go func() {
			holder <- f.s.WithTx(ctx, func(tx store.Store) error {
				_, err := tx.Images().LockReady(ctx, f.ada, []domain.ID{img})
				close(locked)
				<-release
				return err
			})
		}()
		<-locked
		saved := make(chan error, 1)
		go func() { _, err := create(f, f.ada, img); saved <- err }()
		select {
		case err := <-saved:
			t.Errorf("a save did not wait for the lock: %v", err)
		case <-time.After(200 * time.Millisecond):
		}
		close(release)
		if err := <-holder; err != nil {
			t.Fatal(err)
		}
		if err := <-saved; err != nil {
			t.Fatal(err)
		}
	})

	// A seeding run holds the owner's lock when it comes to a problem. An
	// edit must therefore not hold that problem while it waits for the lock:
	// Postgres would have to abort one of the two.
	t.Run("an edit does not deadlock with a holder of the owner's lock", func(t *testing.T) {
		f := setup(t)
		img := image(t, f, f.ada, images.StateReady)
		p := mustCreate(t, f, f.ada)
		actor := domain.Actor{Kind: domain.ActorHuman, UserID: f.ada}
		edit := func(svc *problems.Service, prompt string) error {
			_, err := svc.Edit(ctx, actor, p.ID, p.ETag(), problems.EditInput{ChangeKind: problems.ChangeMinor, Prompt: &prompt})
			return err
		}
		other := make(chan error, 1)
		err := f.s.WithTx(ctx, func(tx store.Store) error {
			if err := tx.Tags().LockOwner(ctx, f.ada); err != nil {
				return err
			}
			go func() { other <- edit(f.probs, "![a](image:"+img.String()+")") }()
			// Time for the other edit to take what it takes before it waits.
			time.Sleep(300 * time.Millisecond)
			return edit(problems.NewService(tx.Problems(), store.ProblemsTx(tx), domain.SystemClock{}, ids), "first")
		})
		if err != nil {
			t.Errorf("the holder of the lock: %v", err)
		}
		// The other edit comes second and finds its ETag stale.
		var pe *platform.Problem
		if err := <-other; !errors.As(err, &pe) || pe.Status != http.StatusPreconditionFailed {
			t.Errorf("the waiting edit = %v, want 412", err)
		}
	})

	// Images and references are not exported yet; a problem that names one
	// still exports and imports, its text as written.
	t.Run("a problem with a reference survives export and import", func(t *testing.T) {
		f := setup(t)
		p := mustCreate(t, f, f.ada, image(t, f, f.ada, images.StateReady))
		to, _ := newStore(t)
		if _, err := ImportBytes(t, to, ExportBytes(t, f.s, f.ada)); err != nil {
			t.Fatal(err)
		}
		v, err := to.Problems().GetVersion(ctx, f.ada, p.ID, 1)
		if err != nil || v.Prompt != p.Prompt {
			t.Errorf("imported prompt = %q, %v", v.Prompt, err)
		}
		if got, err := to.Images().Refs(ctx, f.ada, p.ID); err != nil || len(got) != 0 {
			t.Errorf("imported refs = %v, %v", got, err)
		}
	})

	t.Run("concurrent saves and deletes of shared images", func(t *testing.T) {
		f := setup(t)
		imgs := []domain.ID{image(t, f, f.ada, images.StateReady), image(t, f, f.ada, images.StateReady),
			image(t, f, f.ada, images.StateReady)}
		reversed := slices.Clone(imgs)
		slices.Reverse(reversed)
		start := time.Now().Truncate(time.Millisecond)
		const each = 8
		made := make([]problems.View, each)
		run := func(fn func(i int) error) {
			t.Helper()
			var wg sync.WaitGroup
			errs := make(chan error, each)
			for i := range each {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := fn(i); err != nil {
						errs <- err
					}
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Error(err)
			}
		}
		run(func(i int) error {
			order := imgs
			if i%2 == 1 {
				order = reversed
			}
			v, err := create(f, f.ada, order...)
			made[i] = v
			return err
		})
		if t.Failed() {
			return
		}
		// Every last reference goes at once: exactly one of the deletes has to
		// notice, so none may look before the others have committed.
		run(func(i int) error {
			return f.probs.Delete(context.WithoutCancel(ctx), f.ada, made[i].ID, made[i].ETag())
		})
		for _, id := range imgs {
			if got := since(t, f, id); got.Before(start) {
				t.Errorf("image %s: unreferenced_since = %v, want from %v", id, got, start)
			}
		}
	})
}
