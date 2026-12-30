// SPDX-License-Identifier: Apache-2.0

package images

import (
	"context"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
)

func TestUploadSlotsBoundUploads(t *testing.T) {
	s := newSlots(UploadSlots, UploadSlotsPerUser)
	ids := domain.NewIDGenerator(domain.SystemClock{})
	short := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(t.Context(), 20*time.Millisecond)
	}
	var held []func()
	take := func(user domain.ID, want bool) {
		t.Helper()
		ctx, cancel := short()
		defer cancel()
		release, err := s.acquire(ctx, user)
		if (err == nil) != want {
			t.Fatalf("acquire = %v, want success %v", err, want)
		}
		if err == nil {
			held = append(held, release)
		}
	}
	first := ids.New()
	for range UploadSlotsPerUser {
		take(first, true)
	}
	take(first, false) // one user cannot take every slot
	for range UploadSlots - UploadSlotsPerUser {
		take(ids.New(), true)
	}
	take(ids.New(), false) // the total is bounded
	held[0]()
	held = held[1:]
	take(ids.New(), true)
	for _, release := range held {
		release()
	}
	if len(s.users) != 0 || len(s.total) != 0 {
		t.Fatalf("left %d users and %d slots", len(s.users), len(s.total))
	}
}
