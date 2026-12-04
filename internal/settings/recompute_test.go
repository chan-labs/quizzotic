// SPDX-License-Identifier: Apache-2.0

package settings_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/attempts"
	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/fsrs"
	"github.com/chan-labs/quizzotic/internal/review"
	"github.com/chan-labs/quizzotic/internal/settings"
)

// These tests join the settings service to the real review.Service over an
// in-memory store holding one user with one live, answered problem.

type world struct {
	mu        sync.Mutex // one transaction at a time, as on SQLite
	overrides settings.Overrides
	card      review.Card
	problem   domain.ID
	log       []attempts.Attempt
}

type settingsTx struct{ w *world }

func (t settingsTx) InTx(_ context.Context, fn func(settings.Repos) error) error {
	t.w.mu.Lock()
	defer t.w.mu.Unlock()
	return fn(settings.Repos{Settings: settingsRepo(t)})
}

type settingsRepo struct{ w *world }

func (r settingsRepo) Get(context.Context, domain.ID) (settings.Overrides, error) {
	return r.w.overrides, nil
}

func (r settingsRepo) GetForUpdate(ctx context.Context, id domain.ID) (settings.Overrides, error) {
	return r.Get(ctx, id)
}

func (r settingsRepo) Replace(_ context.Context, _ domain.ID, o settings.Overrides) error {
	r.w.overrides = o
	return nil
}

type reviewTx struct{ w *world }

func (t reviewTx) InTx(_ context.Context, fn func(review.Scope) error) error {
	t.w.mu.Lock()
	defer t.w.mu.Unlock()
	return fn(review.Scope{Cards: cardRepo{w: t.w}, Attempts: t.w, Problems: t.w, Params: t.w})
}

// cardRepo implements the calls a rebuild makes; any other panics.
type cardRepo struct {
	review.Repo
	w *world
}

func (cardRepo) LockOwner(context.Context, domain.ID) error { return nil }

func (r cardRepo) DeleteAll(context.Context, domain.ID) error {
	r.w.card = review.Card{}
	return nil
}

func (r cardRepo) Put(_ context.Context, _ domain.ID, c review.Card) error {
	r.w.card = c
	return nil
}

func (w *world) ForCard(context.Context, domain.ID, domain.ID, int) ([]attempts.Attempt, error) {
	return w.log, nil
}

func (w *world) Epoch(context.Context, domain.ID, domain.ID) (review.ProblemEpoch, error) {
	return review.ProblemEpoch{ID: w.problem, Live: true, Epoch: 1}, nil
}

func (w *world) LiveEpochs(context.Context, domain.ID) ([]review.ProblemEpoch, error) {
	return []review.ProblemEpoch{{ID: w.problem, Live: true, Epoch: 1}}, nil
}

func defaults() settings.Defaults { return settings.DefaultsFromConfig(config.Default().Scheduling) }

func (w *world) Params(context.Context, domain.ID) (fsrs.Params, error) {
	p := fsrs.Default()
	p.DesiredRetention = settings.Resolve(defaults(), w.overrides).DesiredRetention
	return p, nil
}

// cardAt is the card the attempt log folds to at the given retention.
func (w *world) cardAt(retention float64) review.Card {
	p := fsrs.Default()
	p.DesiredRetention = retention
	c, _ := review.Fold(p, w.log)
	return c
}

func (w *world) assertConverged(t *testing.T, retention float64) {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if got := settings.Resolve(defaults(), w.overrides).DesiredRetention; got != retention {
		t.Fatalf("stored retention = %v, want %v", got, retention)
	}
	if want := w.cardAt(retention); !w.card.Due.Equal(want.Due) {
		t.Fatalf("card due %v, want %v (retention %v)", w.card.Due, want.Due, retention)
	}
}

// hooked runs before ahead of every recompute; an error from it replaces the
// recompute.
type hooked struct {
	*review.Service
	before func() error
}

func (h hooked) RecomputeCards(ctx context.Context, userID domain.ID) error {
	if err := h.before(); err != nil {
		return err
	}
	return h.Service.RecomputeCards(ctx, userID)
}

func newWorld(before func() error) (*world, *settings.Service, domain.ID) {
	ids := domain.NewIDGenerator(domain.SystemClock{})
	user := ids.New()
	w := &world{problem: ids.New()}
	right := true
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	for i := range 4 {
		w.log = append(w.log, attempts.Attempt{AutoCorrect: &right, AnsweredAt: at.AddDate(0, 0, 3*i)})
	}
	svc := settings.NewService(settingsTx{w}, defaults(),
		settings.WithRetentionRecomputer(hooked{review.NewService(reviewTx{w}), before}))
	return w, svc, user
}

func retention(v float64) settings.Overrides { return settings.Overrides{DesiredRetention: &v} }

// Updates commit in the order A, B and recompute in the order B, A.
func TestConcurrentUpdatesLeaveCardsAtStoredRetention(t *testing.T) {
	var calls sync.Mutex
	n := 0
	blocked, release := make(chan struct{}), make(chan struct{})
	w, svc, user := newWorld(func() error {
		calls.Lock()
		n++
		first := n == 1
		calls.Unlock()
		if first {
			close(blocked)
			<-release
		}
		return nil
	})
	if w.cardAt(0.8).Due.Equal(w.cardAt(0.7).Due) {
		t.Fatal("fixture: the two retentions schedule the same")
	}

	ctx := t.Context()
	errA := make(chan error, 1)
	go func() {
		_, err := svc.Update(ctx, user, retention(0.8))
		errA <- err
	}()
	<-blocked // A has committed and its recompute has not run
	_, errB := svc.Update(ctx, user, retention(0.7))
	close(release)
	if err := errors.Join(errB, <-errA); err != nil {
		t.Fatal(err)
	}
	w.assertConverged(t, 0.7)
}

// A failed recompute leaves the setting stored and the cards stale; the next
// recompute that runs brings them to what is stored.
func TestRecomputeSucceedsAfterAFailure(t *testing.T) {
	boom := errors.New("boom")
	fail := true
	w, svc, user := newWorld(func() error {
		if fail {
			fail = false
			return boom
		}
		return nil
	})
	ctx := t.Context()
	if _, err := svc.Update(ctx, user, retention(0.8)); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if _, err := svc.Update(ctx, user, retention(0.7)); err != nil {
		t.Fatal(err)
	}
	w.assertConverged(t, 0.7)
}
