// SPDX-License-Identifier: Apache-2.0

package images

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/imagefile"
	"github.com/chan-labs/quizzotic/internal/platform"
)

// maxStills bounds how many stills are cut at once, each of which holds a
// whole file in memory.
const maxStills = 4

// Options configures the service. The zero value has no bucket: upload and
// content answer 501.
type Options struct {
	// Bucket holds the files; nil when none is configured. It must be a nil
	// interface, not a typed nil.
	Bucket bucket.Bucket
	// MaxBytes limits one uploaded file and QuotaBytes each user's images.
	MaxBytes, QuotaBytes int64
}

// Service holds the rules for images.
type Service struct {
	repo   Repo
	tx     Transactor
	clock  domain.Clock
	ids    *domain.IDGenerator
	o      Options
	stills chan struct{}
}

// NewService builds a Service. repo serves single reads and tx the
// transactions.
func NewService(repo Repo, tx Transactor, clock domain.Clock, ids *domain.IDGenerator, o Options) *Service {
	return &Service{repo: repo, tx: tx, clock: clock, ids: ids, o: o, stills: make(chan struct{}, maxStills)}
}

// Enabled reports whether a bucket is configured.
func (s *Service) Enabled() bool { return s.o.Bucket != nil }

// MaxBytes is the largest file an upload accepts.
func (s *Service) MaxBytes() int64 { return s.o.MaxBytes }

// NotConfigured is the error for upload and content without a bucket.
func NotConfigured() error {
	return platform.NewProblem(platform.TypeNotImplemented, http.StatusNotImplemented, "image upload is not configured on this server")
}

// TooLarge is the error for a file over the byte limit.
func (s *Service) TooLarge() error {
	return platform.NewProblem(platform.TypeTooLarge, http.StatusRequestEntityTooLarge,
		"image is over the limit of "+strconv.FormatInt(s.o.MaxBytes, 10)+" bytes")
}

// unavailable is a 503 that keeps the cause for the log.
func unavailable(cause error) error {
	p := platform.NewProblem(platform.TypeUnavailable, http.StatusServiceUnavailable, "image storage is unavailable; try again later")
	return fmt.Errorf("%w: %w", p, cause)
}

// Upload checks data and stores it as actor's image. Uploading a file the
// owner already has returns that image, restarts its grace period and writes
// the file again; created reports whether a new image was made.
//
// The order matters: check the file, save the row as pending (with the quota
// check, in one transaction locked per user), write the file, mark the row
// ready. A failed write leaves the pending row, which a retry finishes and
// collection eventually removes.
func (s *Service) Upload(ctx context.Context, actor domain.Actor, data []byte) (_ Image, created bool, err error) {
	ctx, end := platform.TraceMethod(ctx, "images.Upload")
	defer end(&err)
	if !s.Enabled() {
		return Image{}, false, NotConfigured()
	}
	file, err := imagefile.Clean(data, s.o.MaxBytes)
	switch {
	case errors.Is(err, imagefile.ErrTooLarge):
		return Image{}, false, s.TooLarge()
	case errors.Is(err, imagefile.ErrUnsupportedType):
		return Image{}, false, platform.NewProblem(platform.TypeUnsupportedMedia, http.StatusUnsupportedMediaType,
			"the file is not a PNG, JPEG, WebP or GIF image")
	case errors.Is(err, imagefile.ErrInvalid):
		return Image{}, false, platform.Validation(err.Error())
	case err != nil:
		return Image{}, false, err
	}
	sum := sha256.Sum256(file.Data)
	hash := hex.EncodeToString(sum[:])
	owner := actor.UserID

	var img Image
	err = s.tx.InTx(ctx, func(r Repo) error {
		if err := r.LockOwner(ctx, owner); err != nil {
			return err
		}
		now := s.clock.Now().UTC().Truncate(time.Millisecond)
		found, err := r.GetByHash(ctx, owner, hash)
		if err == nil {
			img, created = found, false
			img.UnreferencedSince = now
			return r.Touch(ctx, owner, img.ID, now)
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		used, err := r.Usage(ctx, owner)
		if err != nil {
			return err
		}
		size := int64(len(file.Data))
		if size > s.o.QuotaBytes-used {
			return platform.NewProblem(platform.TypeQuotaExceeded, http.StatusConflict,
				fmt.Sprintf("image quota exceeded: %d of %d bytes used, this image needs %d", used, s.o.QuotaBytes, size))
		}
		img, created = Image{
			ID: s.ids.New(), OwnerID: owner, SHA256: hash, MediaType: file.Type, Bytes: size,
			Width: file.Width, Height: file.Height, Frames: file.Frames, State: StatePending,
			UnreferencedSince: now, CreatedBy: actor, CreatedAt: now,
		}, true
		return r.Insert(ctx, owner, img)
	})
	if err != nil {
		return Image{}, false, err
	}

	if err := s.o.Bucket.Put(ctx, img.Key(), file.Data, string(img.MediaType)); err != nil {
		return Image{}, false, unavailable(err)
	}
	if err := s.tx.InTx(ctx, func(r Repo) error { return r.MarkReady(ctx, owner, img.ID) }); err != nil {
		// Collection only takes a pending image long after writes time out, so
		// this is not expected; it is not reported as the caller's 404.
		return Image{}, false, fmt.Errorf("images: mark ready: %v", err) //nolint:errorlint // deliberately not wrapped
	}
	img.State = StateReady
	return img, created, nil
}

// Get returns the owner's ready image. Anything else is ErrNotFound.
func (s *Service) Get(ctx context.Context, ownerID domain.ID, id string) (_ Image, err error) {
	ctx, end := platform.TraceMethod(ctx, "images.Get")
	defer end(&err)
	parsed, err := domain.ParseID(id)
	if err != nil {
		return Image{}, ErrNotFound
	}
	img, err := s.repo.Get(ctx, ownerID, parsed)
	if err != nil {
		return Image{}, err
	}
	if img.State != StateReady {
		return Image{}, ErrNotFound
	}
	return img, nil
}

// List returns a page of the owner's ready images and the next cursor.
func (s *Service) List(ctx context.Context, ownerID domain.ID, p platform.Page) (_ []Image, _ string, err error) {
	ctx, end := platform.TraceMethod(ctx, "images.List")
	defer end(&err)
	after := domain.Nil
	if p.Cursor != "" {
		id, err := domain.ParseID(p.Cursor)
		if err != nil {
			return nil, "", platform.BadRequest("invalid cursor")
		}
		after = id
	}
	out, err := s.repo.ListReady(ctx, ownerID, after, p.Limit+1)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) > p.Limit {
		out = out[:p.Limit]
		next = out[len(out)-1].ID.String()
	}
	return out, next, nil
}

// Content is an image file being read. The caller closes Body.
type Content struct {
	Body io.ReadCloser
	Size int64
}

// ErrFileMissing: the row exists and the bucket has no (or not the whole) file.
var ErrFileMissing = errors.New("images: file missing from the bucket")

// Open reads the file of img, which the caller got from Get (the owner check),
// or the first frame of an animated GIF when still is set.
func (s *Service) Open(ctx context.Context, img Image, still bool) (_ Content, err error) {
	ctx, end := platform.TraceMethod(ctx, "images.Open")
	defer end(&err)
	if !s.Enabled() {
		return Content{}, NotConfigured()
	}
	obj, err := s.o.Bucket.Get(ctx, img.Key())
	switch {
	case errors.Is(err, bucket.ErrNotFound):
		return Content{}, ErrFileMissing
	case err != nil:
		return Content{}, unavailable(err)
	}
	if obj.Size >= 0 && obj.Size != img.Bytes {
		_ = obj.Body.Close()
		return Content{}, fmt.Errorf("%w: %d bytes stored, want %d", ErrFileMissing, obj.Size, img.Bytes)
	}
	if !still || !img.animated() {
		return Content{Body: obj.Body, Size: img.Bytes}, nil
	}

	defer func() { _ = obj.Body.Close() }()
	select {
	case s.stills <- struct{}{}:
		defer func() { <-s.stills }()
	case <-ctx.Done():
		return Content{}, unavailable(ctx.Err())
	}
	data, err := io.ReadAll(io.LimitReader(obj.Body, img.Bytes))
	if err != nil {
		return Content{}, unavailable(err)
	}
	first, err := imagefile.FirstFrame(data)
	if err != nil {
		return Content{}, fmt.Errorf("%w: not the stored GIF: %v", ErrFileMissing, err) //nolint:errorlint // the class is ErrFileMissing
	}
	return Content{Body: io.NopCloser(bytes.NewReader(first)), Size: int64(len(first))}, nil
}
