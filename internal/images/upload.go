// SPDX-License-Identifier: Apache-2.0

package images

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"sync"
	"time"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/platform"
)

// A raw upload is the whole file as the request body. It is read into memory
// (and rewritten into a second copy), so how many are held at once is bounded:
// at most UploadSlots, about 2 × images.max_bytes each, and UploadSlotsPerUser
// of them for one user, so one slow client cannot take them all.
const (
	UploadSlots        = 4
	UploadSlotsPerUser = 2
	// UploadReadTimeout replaces the server's read timeout while a raw upload
	// is read, so a large file fits through a slow link.
	UploadReadTimeout = 5 * time.Minute
	// uploadSlotWait is how long an upload waits for a slot before a 503.
	uploadSlotWait = 30 * time.Second
)

// ReadUploads is the middleware that reads the body of a raw POST /images. It
// is what exempts the raw form, and nothing else, from platform.MaxBodyBytes
// and from the server's read timeout. It must run after authentication and
// before the idempotency middleware, which hashes the bytes it leaves in the
// request context (platform.BufferedBody) and does not read the body itself.
func (h *Handler) ReadUploads(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The router strips APIPrefix before the middleware runs.
		if r.Method != http.MethodPost || r.URL.Path != "/images" || isJSON(r) || h.svc == nil {
			next.ServeHTTP(w, r)
			return
		}
		if !h.svc.Enabled() {
			platform.WriteError(w, r, NotConfigured())
			return
		}
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		limit := h.svc.MaxBytes()
		if r.ContentLength > limit {
			platform.WriteError(w, r, h.svc.TooLarge())
			return
		}
		wait, cancel := context.WithTimeout(r.Context(), uploadSlotWait)
		release, err := h.slots.acquire(wait, p.UserID)
		cancel()
		if err != nil {
			w.Header().Set("Retry-After", "10")
			platform.WriteError(w, r, platform.NewProblem(platform.TypeUnavailable, http.StatusServiceUnavailable,
				"too many uploads at once; try again shortly"))
			return
		}
		defer release()

		// Not supported by every writer (the in-process MCP loopback), where
		// there is no connection to time out.
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(UploadReadTimeout))
		var buf bytes.Buffer
		if r.ContentLength > 0 {
			buf.Grow(int(r.ContentLength) + bytes.MinRead) // one allocation
		}
		if _, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, limit)); err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				platform.WriteError(w, r, h.svc.TooLarge())
			} else {
				platform.WriteError(w, r, platform.BadRequest("could not read request body"))
			}
			return
		}
		data := buf.Bytes()
		r = r.WithContext(platform.WithBufferedBody(r.Context(), data))
		r.Body = io.NopCloser(bytes.NewReader(data))
		next.ServeHTTP(w, r)
	})
}

// isJSON reports whether the request is the JSON body form. Every other
// content type is a raw file, whose type is detected from its bytes.
func isJSON(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

func (h *Handler) principal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	if h.svc == nil {
		platform.WriteError(w, r, platform.NotFound("no such resource"))
		return auth.Principal{}, false
	}
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		platform.WriteError(w, r, platform.Unauthorized("authentication required"))
	}
	return p, ok
}

// slots bounds the uploads held in memory, in total and per user.
type slots struct {
	total chan struct{}

	mu    sync.Mutex
	users map[domain.ID]*userSlots
}

type userSlots struct {
	ch   chan struct{}
	refs int
}

func newSlots() *slots {
	return &slots{total: make(chan struct{}, UploadSlots), users: map[domain.ID]*userSlots{}}
}

// acquire takes a slot for user, waiting until ctx is done.
func (s *slots) acquire(ctx context.Context, user domain.ID) (release func(), err error) {
	s.mu.Lock()
	u := s.users[user]
	if u == nil {
		u = &userSlots{ch: make(chan struct{}, UploadSlotsPerUser)}
		s.users[user] = u
	}
	u.refs++
	s.mu.Unlock()
	forget := func() {
		s.mu.Lock()
		if u.refs--; u.refs == 0 {
			delete(s.users, user)
		}
		s.mu.Unlock()
	}
	// The user's slot first, so a user's queue does not hold shared slots.
	select {
	case u.ch <- struct{}{}:
	case <-ctx.Done():
		forget()
		return nil, ctx.Err()
	}
	select {
	case s.total <- struct{}{}:
	case <-ctx.Done():
		<-u.ch
		forget()
		return nil, ctx.Err()
	}
	return func() {
		<-s.total
		<-u.ch
		forget()
	}, nil
}
