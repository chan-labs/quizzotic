// SPDX-License-Identifier: Apache-2.0

// Package seedrun applies seed files to a store: it picks the owner and wires
// the loader to the store's services. `quizzotic admin seed` and `storage.seed`
// on serve start both use it.
package seedrun

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/seed"
	"github.com/chan-labs/quizzotic/internal/store"
)

// ErrNoOwner: no owner was given and the store does not have exactly one
// user. The wrapped message says which.
var ErrNoOwner = errors.New("seed: cannot choose an owner")

// ResolveOwner returns the user who will own seeded rows: the user whose ID is
// owner, or, when owner is empty, the only user.
func ResolveOwner(ctx context.Context, st store.Store, owner string) (domain.ID, error) {
	if owner != "" {
		id, err := domain.ParseID(owner)
		if err != nil {
			return domain.Nil, fmt.Errorf("seed: --owner %q is not a user ID", owner)
		}
		if _, err := st.Users().Get(ctx, id); err != nil {
			if errors.Is(err, auth.ErrNotFound) {
				return domain.Nil, fmt.Errorf("seed: no user %s", owner)
			}
			return domain.Nil, err
		}
		return id, nil
	}
	u, err := st.Users().Sole(ctx)
	switch {
	case errors.Is(err, auth.ErrNotFound):
		return domain.Nil, fmt.Errorf("%w: there are no users yet (a user is created on first sign-in)", ErrNoOwner)
	case errors.Is(err, auth.ErrAmbiguous):
		return domain.Nil, fmt.Errorf("%w: there is more than one user; pass --owner <user id>", ErrNoOwner)
	case err != nil:
		return domain.Nil, err
	}
	return u.ID, nil
}

// Option changes how a seed file is applied.
type Option func(*options)

type options struct{ images seed.Uploader }

// WithImages sets where image files are uploaded (images.Service). Without it
// a file that needs an upload fails with seed.ErrImages.
func WithImages(u seed.Uploader) Option { return func(o *options) { o.images = u } }

// ApplyFile applies a loaded seed file for ownerID.
func ApplyFile(ctx context.Context, st store.Store, ownerID domain.ID, f *seed.File, opts ...Option) (seed.Report, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	clock := domain.SystemClock{}
	tx := store.SeedTx(st, clock, domain.NewIDGenerator(clock), store.NewMastery(store.DefaultCards(), clock))
	return seed.NewLoader(tx).WithImages(o.images).Apply(ctx, ownerID, f)
}

// ImageTimeout is how long a start spends, in total, uploading images.
const ImageTimeout = 30 * time.Second

// Startup is what `storage.seed` does on serve start.
type Startup struct {
	// Specs are file paths or builtin:<name>.
	Specs []string
	// Images is where image files are uploaded.
	Images seed.Uploader
	// ImageTimeout, when positive, replaces the ImageTimeout constant.
	ImageTimeout time.Duration
	// Applied is told of each pack that was applied, and Skipped of each that
	// was left out because its images cannot be uploaded.
	Applied func(spec string, rep seed.Report)
	Skipped func(spec string, err error)
}

// Run applies every pack for the sole user. Every one is read and checked
// first, so a bad one fails before anything is written. When there is no
// single user to own the rows it applies nothing and returns the reason as
// skipped (err stays nil): that is not a failure. A pack whose images cannot
// be uploaded is left out whole, for the next start to try again; the bucket
// is given up on at its first failure or after ImageTimeout in total.
func (s Startup) Run(ctx context.Context, st store.Store) (skipped error, err error) {
	if len(s.Specs) == 0 {
		return nil, nil //nolint:nilnil // both results are errors: nothing skipped, no failure
	}
	files := make([]*seed.File, len(s.Specs))
	for i, spec := range s.Specs {
		f, err := seed.Load(spec)
		if err != nil {
			return nil, err
		}
		files[i] = f
	}
	owner, err := ResolveOwner(ctx, st, "")
	if errors.Is(err, ErrNoOwner) {
		return err, nil
	}
	if err != nil {
		return nil, err
	}
	var opts []Option
	if s.Images != nil {
		left := ImageTimeout
		if s.ImageTimeout > 0 {
			left = s.ImageTimeout
		}
		opts = append(opts, WithImages(&limitedUploader{up: s.Images, left: left}))
	}
	for i, f := range files {
		rep, err := ApplyFile(ctx, st, owner, f, opts...)
		switch {
		case errors.Is(err, seed.ErrImages):
			if s.Skipped != nil {
				s.Skipped(s.Specs[i], err)
			}
		case err != nil:
			return nil, fmt.Errorf("%s: %w", s.Specs[i], err)
		case s.Applied != nil:
			s.Applied(s.Specs[i], rep)
		}
	}
	return nil, nil //nolint:nilnil // both results are errors: nothing skipped, no failure
}

// limitedUploader gives up on the bucket at its first failure, or when the
// time for it is used up, so that a start is not held up by an outage. A
// refusal that says nothing about the bucket, such as the quota, does not.
type limitedUploader struct {
	up     seed.Uploader
	left   time.Duration
	gaveUp error
}

func (u *limitedUploader) Upload(ctx context.Context, actor domain.Actor, data []byte) (images.Image, bool, error) {
	if u.gaveUp != nil {
		return images.Image{}, false, u.gaveUp
	}
	bounded, cancel := context.WithTimeout(ctx, u.left)
	defer cancel()
	start := time.Now()
	img, created, err := u.up.Upload(bounded, actor, data)
	u.left -= time.Since(start)
	var p *platform.Problem
	switch {
	case err != nil && ctx.Err() == nil && (bounded.Err() != nil ||
		errors.As(err, &p) && p.Status == http.StatusServiceUnavailable):
		u.gaveUp = errors.New("the bucket failed earlier in this start and is not tried again")
	case u.left <= 0:
		u.gaveUp = errors.New("the time to upload images at start is used up")
	}
	return img, created, err
}
