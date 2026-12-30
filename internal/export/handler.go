// SPDX-License-Identifier: Apache-2.0

package export

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/platform"
)

// An export holds temporary files and, while the client takes it, a
// connection, so how many run at once and for how long is bounded.
const (
	Slots        = 4
	SlotsPerUser = 1
	// MaxDuration is the longest one export may take, start to end.
	MaxDuration = time.Hour
	// WriteIdleTimeout is how long the client may take no data.
	WriteIdleTimeout = 2 * time.Minute
)

// Limits replaces MaxDuration and WriteIdleTimeout where positive (tests use
// short ones).
type Limits struct {
	MaxDuration, WriteIdleTimeout time.Duration
}

// Handler serves GET /export. HTTP concerns only; the work is Service's.
type Handler struct {
	svc    *Service
	logger *slog.Logger
	limits Limits

	mu      sync.Mutex
	running map[domain.ID]int
	total   int
}

// NewHandler builds a Handler. A nil logger means slog.Default(); a nil
// service answers every request 404.
func NewHandler(svc *Service, logger *slog.Logger, limits ...Limits) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	l := Limits{MaxDuration: MaxDuration, WriteIdleTimeout: WriteIdleTimeout}
	for _, o := range limits {
		if o.MaxDuration > 0 {
			l.MaxDuration = o.MaxDuration
		}
		if o.WriteIdleTimeout > 0 {
			l.WriteIdleTimeout = o.WriteIdleTimeout
		}
	}
	return &Handler{svc: svc, logger: logger, limits: l, running: map[domain.ID]int{}}
}

// Register mounts the route on the API router. The scope guard has already
// authenticated the request and checked the admin scope.
func (h *Handler) Register(rt *platform.Router) {
	rt.HandleFunc("GET /export", h.Export)
}

// acquire takes an export slot for user, or reports that there is none.
func (h *Handler) acquire(user domain.ID) (release func(), ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.total >= Slots || h.running[user] >= SlotsPerUser {
		return nil, false
	}
	h.total++
	h.running[user]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.total--
		if h.running[user]--; h.running[user] == 0 {
			delete(h.running, user)
		}
	}, true
}

// deadlineWriter gives the client a limited time to take each piece, and none
// past the end of the export.
type deadlineWriter struct {
	w    http.ResponseWriter
	rc   *http.ResponseController
	idle time.Duration
	end  time.Time
	n    int
}

func (d *deadlineWriter) arm() {
	t := time.Now().Add(d.idle)
	if t.After(d.end) {
		t = d.end
	}
	// Not supported by every writer, where there is no connection to stall.
	_ = d.rc.SetWriteDeadline(t)
}

func (d *deadlineWriter) Write(b []byte) (int, error) {
	d.arm()
	n, err := d.w.Write(b)
	d.n += n
	return n, err
}

// Export answers GET /export with the caller's archive, streamed.
func (h *Handler) Export(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		platform.WriteError(w, r, platform.NotFound("no such resource"))
		return
	}
	p, ok := auth.PrincipalFrom(r.Context())
	if !ok {
		platform.WriteError(w, r, platform.Unauthorized("authentication required"))
		return
	}
	// The scope guard already refuses agents (they never hold admin); this
	// keeps the rule even if the route is ever mounted without the guard.
	if p.Kind != auth.KindHuman {
		platform.WriteError(w, r, platform.Forbidden("only a human can export data"))
		return
	}
	headers := func() {
		hdr := w.Header()
		hdr.Set("Content-Type", "application/zip")
		hdr.Set("Content-Disposition", `attachment; filename="quizzotic-export.zip"`)
		hdr.Set("Cache-Control", "no-store")
	}
	// HEAD shares the GET route and must not do the work.
	if r.Method == http.MethodHead {
		headers()
		return
	}
	release, ok := h.acquire(p.UserID)
	if !ok {
		w.Header().Set("Retry-After", "30")
		platform.WriteError(w, r, platform.NewProblem(platform.TypeUnavailable, http.StatusServiceUnavailable,
			"too many exports at once; try again shortly"))
		return
	}
	defer release()
	ctx, cancel := context.WithTimeout(r.Context(), h.limits.MaxDuration)
	defer cancel()
	end, _ := ctx.Deadline()

	archive, err := h.svc.Prepare(ctx, p.UserID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	defer func() { _ = archive.Close() }()

	headers()
	rc := http.NewResponseController(w)
	dw := &deadlineWriter{w: w, rc: rc, idle: h.limits.WriteIdleTimeout, end: end}
	rep, err := archive.Write(ctx, dw)
	if err == nil {
		dw.arm()
		err = rc.Flush()
		if errors.Is(err, http.ErrNotSupported) {
			err = nil
		}
	}
	if err != nil {
		if dw.n == 0 {
			w.Header().Del("Content-Disposition")
			h.fail(w, r, err)
			return
		}
		// Part of the archive is out already. Abort the connection so the
		// client sees a failed transfer, not a complete-looking short file.
		h.logger.ErrorContext(r.Context(), "export failed mid-stream", slog.String("error", err.Error()))
		panic(http.ErrAbortHandler)
	}
	// The server does not reset a handler's deadline for the next request on
	// the connection.
	_ = rc.SetWriteDeadline(time.Time{})
	if len(rep.Missing) > 0 {
		h.logger.WarnContext(r.Context(), "export is missing image files",
			slog.Int("missing", len(rep.Missing)), slog.Int("images", rep.Images))
	}
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		platform.WriteError(w, r, platform.NotFound("no such user"))
		return
	case errors.Is(err, ErrBucketUnavailable):
		h.logger.ErrorContext(r.Context(), "export: storage unavailable", slog.String("error", err.Error()))
		err = platform.NewProblem(platform.TypeUnavailable, http.StatusServiceUnavailable,
			"image storage is unavailable; try again later")
	default:
		h.logger.ErrorContext(r.Context(), "export failed", slog.String("error", err.Error()))
	}
	platform.WriteError(w, r, err)
}
