// SPDX-License-Identifier: Apache-2.0

package images

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/imagefile"
)

// hangingBucket answers Get with a body that never arrives.
type hangingBucket struct{ bucket.Bucket }

func (hangingBucket) Get(ctx context.Context, _ string) (bucket.Object, error) {
	return bucket.Object{Body: io.NopCloser(readerFunc(func([]byte) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	})), Size: -1}, nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A bucket that stalls gives the slot back after the read timeout.
func TestSlowBucketDoesNotKeepStillSlots(t *testing.T) {
	ids := domain.NewIDGenerator(domain.SystemClock{})
	s := NewService(nil, nil, domain.SystemClock{}, ids,
		Options{Bucket: hangingBucket{}, StillReadTimeout: 20 * time.Millisecond})
	img := Image{ID: ids.New(), OwnerID: ids.New(), MediaType: imagefile.GIF, Frames: 2, Bytes: 100}
	for range 3 * StillSlots {
		_, err := s.Open(t.Context(), img, true)
		if err == nil || errors.Is(err, ErrBusy) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("open = %v, want the read timeout", err)
		}
	}
	if len(s.stills.total) != 0 || len(s.stills.users) != 0 {
		t.Fatalf("%d slots, %d users left", len(s.stills.total), len(s.stills.users))
	}
}
