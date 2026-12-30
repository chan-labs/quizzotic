// SPDX-License-Identifier: Apache-2.0

package export

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/platform"
)

// The entries of an archive.
const (
	documentEntry = "export.json"
	missingEntry  = "missing.json"
	imagePrefix   = "images/"
)

const (
	// imageReadTimeout bounds reading one file from the bucket.
	imageReadTimeout = 5 * time.Minute
	// maxBucketFailures is how many reads in a row may fail before the bucket
	// is asked whether it is there at all. If it is not, the remaining files
	// are listed as missing without trying each.
	maxBucketFailures = 3
)

// Why an image file is not in an archive.
const (
	ReasonNotFound   = "not_found"  // the bucket has no such file
	ReasonDamaged    = "damaged"    // the file is not the one the row describes
	ReasonUnreadable = "unreadable" // the bucket did not deliver it
	ReasonNoBucket   = "no_bucket"  // no bucket is configured
)

// Missing is an image whose file is not in the archive.
type Missing struct {
	ImageID string `json:"image_id"`
	Reason  string `json:"reason"`
}

// missingDocument is missing.json.
type missingDocument struct {
	Missing []Missing `json:"missing"`
}

// Report says what an archive holds.
type Report struct {
	// Images is the number of image rows exported.
	Images int
	// Missing lists those whose file is not in the archive.
	Missing []Missing
}

type imageInfo struct {
	id            domain.ID
	sha256        string
	mediaType     string
	bytes         int64
	width, height int64
	frames        int64
}

func imageOfRow(row Row) (imageInfo, error) {
	var i imageInfo
	s, _ := row["id"].(string)
	id, err := domain.ParseID(s)
	if err != nil {
		return i, fmt.Errorf("image ID: %w", err)
	}
	i.id = id
	i.sha256, _ = row["sha256"].(string)
	i.mediaType, _ = row["media_type"].(string)
	i.bytes, _ = row["bytes"].(int64)
	i.width, _ = row["width"].(int64)
	i.height, _ = row["height"].(int64)
	i.frames, _ = row["frames"].(int64)
	return i, nil
}

func objectKey(owner, id domain.ID) string { return images.Image{OwnerID: owner, ID: id}.Key() }

// Archive is one user's export, ready to be written. The document has been
// read; the image files are read while it is written. No database transaction
// is open. The caller closes it.
type Archive struct {
	s      *Service
	owner  domain.ID
	doc    *spool
	images []imageInfo
}

// spool is a temporary file that is removed when closed.
type spool struct{ *os.File }

func newSpool() (*spool, error) {
	f, err := os.CreateTemp("", "quizzotic-*")
	if err != nil {
		return nil, fmt.Errorf("export: temporary file: %w", err)
	}
	// Unlinked at once where the system allows it, so that nothing is left
	// behind if the process dies. Close removes it otherwise.
	_ = os.Remove(f.Name())
	return &spool{f}, nil
}

func (s *spool) Close() error {
	err := s.File.Close()
	_ = os.Remove(s.Name())
	return err
}

func (s *spool) reset() error {
	if err := s.Truncate(0); err != nil {
		return err
	}
	return s.rewind()
}

func (s *spool) rewind() error {
	_, err := s.Seek(0, io.SeekStart)
	return err
}

// Prepare reads the owner's document from one database snapshot into a
// temporary file, so that no transaction outlives the read however slowly the
// archive is taken, and checks that the bucket answers. It returns ErrNotFound
// when there is no such user and ErrBucketUnavailable when the configured
// bucket does not answer.
func (s *Service) Prepare(ctx context.Context, owner domain.ID) (_ *Archive, err error) {
	ctx, end := platform.TraceMethod(ctx, "export.Prepare")
	defer end(&err)
	doc, err := newSpool()
	if err != nil {
		return nil, err
	}
	a := &Archive{s: s, owner: owner, doc: doc}
	defer func() {
		if err != nil {
			_ = a.Close()
		}
	}()
	err = s.tx.ReadSnapshot(ctx, func(repo Repo) error {
		a.images, err = writeDocument(ctx, repo, owner, doc)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := a.probe(ctx); err != nil {
		return nil, err
	}
	return a, nil
}

// probe asks the bucket for one object, so that an outage is reported before
// anything is sent. A file that is not there is an answer.
func (a *Archive) probe(ctx context.Context) error {
	if a.s.bucket == nil {
		return nil
	}
	key := a.probeKey()
	if len(a.images) > 0 {
		key = objectKey(a.owner, a.images[0].id)
	}
	obj, err := a.s.bucket.Get(ctx, key)
	switch {
	case err == nil:
		return obj.Body.Close()
	case errors.Is(err, bucket.ErrNotFound) || a.reachable(ctx):
		return nil
	}
	return fmt.Errorf("%w: %w", ErrBucketUnavailable, err)
}

// probeKey is a key no image has.
func (a *Archive) probeKey() string { return a.owner.String() + "/export-probe" }

// reachable tells an outage from a refused read. Some services answer a read
// of a missing key with "access denied" when the credentials cannot list the
// bucket, while deleting a key that was never there succeeds.
func (a *Archive) reachable(ctx context.Context) bool {
	return a.s.bucket.Delete(ctx, a.probeKey()) == nil
}

// Close releases the temporary file.
func (a *Archive) Close() error { return a.doc.Close() }

// Export writes the owner's archive to w. See Prepare and Archive.Write.
func (s *Service) Export(ctx context.Context, owner domain.ID, w io.Writer) (_ Report, err error) {
	ctx, end := platform.TraceMethod(ctx, "export.Export")
	defer end(&err)
	a, err := s.Prepare(ctx, owner)
	if err != nil {
		return Report{}, err
	}
	defer func() { _ = a.Close() }()
	return a.Write(ctx, w)
}

// entryTime is every entry's timestamp, so that the same data makes the same
// archive.
var entryTime = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// Write writes the archive to w: export.json, images/<image id> for every file
// that can be read, then missing.json for those that cannot. Image files pass
// through a temporary file one at a time, so memory does not grow with them.
// After an error what w got is not a readable archive: it lacks the directory
// a ZIP ends with.
func (a *Archive) Write(ctx context.Context, w io.Writer) (_ Report, err error) {
	ctx, end := platform.TraceMethod(ctx, "export.Write")
	defer end(&err)
	rep := Report{Images: len(a.images), Missing: []Missing{}}
	file, err := newSpool()
	if err != nil {
		return rep, err
	}
	defer func() { _ = file.Close() }()

	zw := zip.NewWriter(w)
	entry := func(name string, method uint16) (io.Writer, error) {
		return zw.CreateHeader(&zip.FileHeader{Name: name, Method: method, Modified: entryTime})
	}
	if err := a.doc.rewind(); err != nil {
		return rep, err
	}
	ew, err := entry(documentEntry, zip.Deflate)
	if err != nil {
		return rep, err
	}
	if _, err := io.Copy(ew, a.doc); err != nil {
		return rep, err
	}

	var health bucketHealth
	for _, img := range a.images {
		reason, err := a.fetch(ctx, img, file, &health)
		if err != nil {
			return rep, err
		}
		if reason != "" {
			rep.Missing = append(rep.Missing, Missing{ImageID: img.id.String(), Reason: reason})
			continue
		}
		if err := file.rewind(); err != nil {
			return rep, err
		}
		// Images are compressed already.
		ew, err := entry(imagePrefix+img.id.String(), zip.Store)
		if err != nil {
			return rep, err
		}
		if _, err := io.Copy(ew, file); err != nil {
			return rep, err
		}
	}

	ew, err = entry(missingEntry, zip.Deflate)
	if err != nil {
		return rep, err
	}
	if err := json.NewEncoder(ew).Encode(missingDocument{rep.Missing}); err != nil {
		return rep, err
	}
	return rep, zw.Close()
}

// bucketHealth follows the reads of one export.
type bucketHealth struct {
	failures int // reads that failed in a row
	down     bool
}

func (a *Archive) failed(ctx context.Context, h *bucketHealth) {
	if h.failures++; h.failures < maxBucketFailures {
		return
	}
	h.failures = 0
	h.down = !a.reachable(ctx)
}

// fetch copies the file of img into dst. It returns why the file cannot be
// included, or an error that ends the export.
func (a *Archive) fetch(ctx context.Context, img imageInfo, dst *spool, health *bucketHealth) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	switch {
	case a.s.bucket == nil:
		return ReasonNoBucket, nil
	case health.down:
		return ReasonUnreadable, nil
	}
	missing := func(reason string, cause error) (string, error) {
		// The export being cancelled is not a file that cannot be read.
		if err := ctx.Err(); err != nil {
			return "", err
		}
		attrs := []any{slog.String("image_id", img.id.String()), slog.String("reason", reason)}
		if cause != nil {
			attrs = append(attrs, slog.String("error", cause.Error()))
		}
		a.s.logger.WarnContext(ctx, "export: image file not included", attrs...)
		return reason, nil
	}

	rctx, cancel := context.WithTimeout(ctx, imageReadTimeout)
	defer cancel()
	obj, err := a.s.bucket.Get(rctx, objectKey(a.owner, img.id))
	switch {
	case errors.Is(err, bucket.ErrNotFound):
		health.failures = 0
		return missing(ReasonNotFound, nil)
	case err != nil:
		a.failed(ctx, health)
		return missing(ReasonUnreadable, err)
	}
	defer func() { _ = obj.Body.Close() }()
	if err := dst.reset(); err != nil {
		return "", err
	}
	src := &readRecorder{r: io.LimitReader(obj.Body, img.bytes+1)}
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, hash), src)
	switch {
	case src.err != nil:
		a.failed(ctx, health)
		return missing(ReasonUnreadable, src.err)
	case err != nil:
		return "", fmt.Errorf("export: temporary file: %w", err)
	}
	health.failures = 0
	if n != img.bytes || hex.EncodeToString(hash.Sum(nil)) != img.sha256 {
		return missing(ReasonDamaged, nil)
	}
	return "", nil
}

// readRecorder tells a failed read apart from a failed write after io.Copy.
type readRecorder struct {
	r   io.Reader
	err error
}

func (r *readRecorder) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}
