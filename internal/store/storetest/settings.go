// SPDX-License-Identifier: Apache-2.0

package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/settings"
	"github.com/chan-labs/quizzotic/internal/store"
)

func runSettings(t *testing.T, newStore NewStore) {
	ctx := t.Context()
	ids := domain.NewIDGenerator(domain.SystemClock{})

	t.Run("new user has no overrides", func(t *testing.T) {
		s, _ := newStore(t)
		u := newUser(ids, "ada")
		if err := s.Users().Create(ctx, u); err != nil {
			t.Fatal(err)
		}
		got, err := s.Settings().Get(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got != (settings.Overrides{}) {
			t.Fatalf("got %+v, want zero", got)
		}
	})

	t.Run("replace round trips and clears", func(t *testing.T) {
		s, _ := newStore(t)
		u := newUser(ids, "ada")
		steps := []string{"2m", "15m"}
		u.Scheduling = auth.Scheduling{LearningSteps: steps}
		if err := s.Users().Create(ctx, u); err != nil {
			t.Fatal(err)
		}
		ret, wtb := 0.85, 1.5
		npd, mrd, ni, roh, tz := 5, 100, 3, 6, "Europe/London"
		full := settings.Overrides{DesiredRetention: &ret, NewPerDay: &npd, MaxReviewsPerDay: &mrd,
			NewInterval: &ni, WeakTagBoost: &wtb, RolloverHour: &roh, Timezone: &tz}
		if err := s.Settings().Replace(ctx, u.ID, full); err != nil {
			t.Fatal(err)
		}
		got, err := s.Settings().Get(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if *got.DesiredRetention != ret || *got.NewPerDay != npd || *got.MaxReviewsPerDay != mrd ||
			*got.NewInterval != ni || *got.WeakTagBoost != wtb || *got.RolloverHour != roh || *got.Timezone != tz {
			t.Fatalf("got %+v", got)
		}
		// Other user columns survive.
		usr, _ := s.Users().Get(ctx, u.ID)
		if usr.DisplayName != "ada" || len(usr.Scheduling.LearningSteps) != 2 {
			t.Fatalf("user clobbered: %+v", usr)
		}
		// A zero value is a real override, distinct from nil.
		zero := 0
		if err := s.Settings().Replace(ctx, u.ID, settings.Overrides{NewPerDay: &zero, RolloverHour: &zero}); err != nil {
			t.Fatal(err)
		}
		got, _ = s.Settings().Get(ctx, u.ID)
		if got.NewPerDay == nil || *got.NewPerDay != 0 || got.RolloverHour == nil || *got.RolloverHour != 0 ||
			got.DesiredRetention != nil || got.Timezone != nil {
			t.Fatalf("after replace: %+v", got)
		}
	})

	t.Run("missing user", func(t *testing.T) {
		s, _ := newStore(t)
		if _, err := s.Settings().Get(ctx, ids.New()); !errors.Is(err, settings.ErrNotFound) {
			t.Fatalf("get: err = %v", err)
		}
		err := s.WithTx(ctx, func(tx store.Store) error {
			_, err := tx.Settings().GetForUpdate(ctx, ids.New())
			return err
		})
		if !errors.Is(err, settings.ErrNotFound) {
			t.Fatalf("get for update: err = %v", err)
		}
		if err := s.Settings().Replace(ctx, ids.New(), settings.Overrides{}); !errors.Is(err, settings.ErrNotFound) {
			t.Fatalf("replace: err = %v", err)
		}
	})

	t.Run("replace is owner scoped", func(t *testing.T) {
		s, _ := newStore(t)
		a, b := newUser(ids, "a"), newUser(ids, "b")
		for _, u := range []auth.User{a, b} {
			if err := s.Users().Create(ctx, u); err != nil {
				t.Fatal(err)
			}
		}
		tz := "Asia/Tokyo"
		if err := s.Settings().Replace(ctx, a.ID, settings.Overrides{Timezone: &tz}); err != nil {
			t.Fatal(err)
		}
		got, _ := s.Settings().Get(ctx, b.ID)
		if got.Timezone != nil {
			t.Fatalf("user b saw user a's settings: %+v", got)
		}
	})

	t.Run("get for update reads the owner's overrides", func(t *testing.T) {
		s, _ := newStore(t)
		a, b := newUser(ids, "a"), newUser(ids, "b")
		for _, u := range []auth.User{a, b} {
			if err := s.Users().Create(ctx, u); err != nil {
				t.Fatal(err)
			}
		}
		tz := "Asia/Tokyo"
		if err := s.Settings().Replace(ctx, a.ID, settings.Overrides{Timezone: &tz}); err != nil {
			t.Fatal(err)
		}
		err := s.WithTx(ctx, func(tx store.Store) error {
			got, err := tx.Settings().GetForUpdate(ctx, a.ID)
			if err != nil {
				return err
			}
			if got.Timezone == nil || *got.Timezone != tz {
				t.Errorf("user a: got %+v", got)
			}
			got, err = tx.Settings().GetForUpdate(ctx, b.ID)
			if got != (settings.Overrides{}) {
				t.Errorf("user b: got %+v, want zero", got)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	// One update is held between its write and its commit while a second one
	// starts. The second must wait and compare against what the first
	// committed: reading the older value, it would take its own save for no
	// change and skip the recompute. The user starts with no overrides, so
	// the lock must hold for a user who is still on the defaults.
	t.Run("overlapping updates each see the committed retention", func(t *testing.T) {
		s, _ := newStore(t)
		u := newUser(ids, "ada")
		if err := s.Users().Create(ctx, u); err != nil {
			t.Fatal(err)
		}
		d := settings.DefaultsFromConfig(config.Default().Scheduling)
		original, changed := d.DesiredRetention, d.DesiredRetention-0.1

		var aRecomputes, bRecomputes recomputeCount
		held, release := make(chan struct{}), make(chan struct{})
		a := settings.NewService(heldTx{store.SettingsTx(s), held, release}, d,
			settings.WithRetentionRecomputer(&aRecomputes))
		b := settings.NewService(store.SettingsTx(s), d, settings.WithRetentionRecomputer(&bRecomputes))

		errA, errB := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := a.Update(ctx, u.ID, settings.Overrides{DesiredRetention: &changed})
			errA <- err
		}()
		select {
		case <-held:
		case err := <-errA:
			t.Fatalf("first update returned before its commit was held: %v", err)
		}
		go func() {
			_, err := b.Update(ctx, u.ID, settings.Overrides{DesiredRetention: &original})
			errB <- err
		}()
		// Give the second update time to read. It cannot finish while the
		// first holds the row, so there is no event to wait for instead.
		select {
		case err := <-errB:
			close(release)
			t.Fatalf("second update finished while the first was uncommitted: %v", errors.Join(err, <-errA))
		case <-time.After(500 * time.Millisecond):
		}
		close(release)
		if err := errors.Join(<-errA, <-errB); err != nil {
			t.Fatal(err)
		}

		got, err := s.Settings().Get(ctx, u.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.DesiredRetention == nil || *got.DesiredRetention != original {
			t.Fatalf("stored %+v, want retention %v", got, original)
		}
		if aRecomputes != 1 || bRecomputes != 1 {
			t.Fatalf("recomputes: first %d, second %d, want 1 each", aRecomputes, bRecomputes)
		}
	})
}

// recomputeCount is a settings.RetentionRecomputer that counts its calls.
type recomputeCount int

func (c *recomputeCount) RecomputeCards(context.Context, domain.ID) error {
	*c++
	return nil
}

// heldTx runs fn, then holds its transaction open: it closes held and commits
// only once release is closed.
type heldTx struct {
	tx      settings.Transactor
	held    chan<- struct{}
	release <-chan struct{}
}

func (h heldTx) InTx(ctx context.Context, fn func(settings.Repos) error) error {
	return h.tx.InTx(ctx, func(r settings.Repos) error {
		if err := fn(r); err != nil {
			return err
		}
		close(h.held)
		<-h.release
		return nil
	})
}
