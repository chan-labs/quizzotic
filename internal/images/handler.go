// SPDX-License-Identifier: Apache-2.0

package images

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/platform"
)

// Handler serves the image endpoints. HTTP concerns only; rules live in
// Service.
type Handler struct {
	svc    *Service
	logger *slog.Logger
	slots  *slots
}

// NewHandler builds a Handler. A nil logger means slog.Default(); a nil
// service answers every request 404.
func NewHandler(svc *Service, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{svc: svc, logger: logger, slots: newSlots(UploadSlots, UploadSlotsPerUser)}
}

// Register mounts the image routes on the API router, and the middleware that
// reads raw uploads. Call it before any other UseAfterAuth, so that the
// idempotency middleware sees the upload already read.
func (h *Handler) Register(rt *platform.Router) {
	rt.HandleFunc("GET /images", h.list)
	rt.HandleFunc("POST /images", h.create)
	rt.HandleFunc("GET /images/{id}", h.get)
	rt.HandleFunc("GET /images/{id}/content", h.content)
	rt.UseAfterAuth(h.ReadUploads)
}

type view struct {
	ID        domain.ID    `json:"id"`
	MediaType string       `json:"media_type"`
	Bytes     int64        `json:"bytes"`
	Width     int          `json:"width"`
	Height    int          `json:"height"`
	Frames    int          `json:"frames"`
	CreatedBy domain.Actor `json:"created_by"`
	CreatedAt time.Time    `json:"created_at"`
}

func viewOf(i Image) view {
	return view{ID: i.ID, MediaType: string(i.MediaType), Bytes: i.Bytes, Width: i.Width, Height: i.Height,
		Frames: i.Frames, CreatedBy: i.CreatedBy, CreatedAt: i.CreatedAt.UTC()}
}

type createBody struct {
	Data string `json:"data"`
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r)
	if !ok {
		return
	}
	if !h.svc.Enabled() {
		platform.WriteError(w, r, NotConfigured())
		return
	}
	// ReadUploads has read a raw body; otherwise this is the JSON form.
	data, raw := platform.BufferedBody(r.Context())
	if !raw {
		var body createBody
		if err := platform.DecodeJSON(w, r, &body); err != nil {
			platform.WriteError(w, r, err)
			return
		}
		var err error
		if data, err = base64.StdEncoding.DecodeString(body.Data); err != nil || len(data) == 0 {
			platform.WriteError(w, r, platform.Validation("invalid body",
				platform.FieldError{Field: "data", Detail: "must be the image file in standard base64"}))
			return
		}
	}
	actor := domain.Actor{Kind: domain.ActorKind(p.Kind), UserID: p.UserID, ClientID: p.ClientID}
	img, created, err := h.svc.Upload(r.Context(), actor, data)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	w.Header().Set("Location", platform.APIPrefix+"/images/"+img.ID.String())
	writeJSON(w, status, viewOf(img))
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r)
	if !ok {
		return
	}
	page, err := platform.ParsePage(r)
	if err != nil {
		platform.WriteError(w, r, err)
		return
	}
	imgs, next, err := h.svc.List(r.Context(), p.UserID, page)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	items := make([]view, len(imgs))
	for i, img := range imgs {
		items[i] = viewOf(img)
	}
	writeJSON(w, http.StatusOK, platform.NewPageResult(items, next))
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r)
	if !ok {
		return
	}
	img, err := h.svc.Get(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, viewOf(img))
}

// content serves the file. The owner check (Get) comes first, before anything
// that would say the image exists, a 304 included.
func (h *Handler) content(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r)
	if !ok {
		return
	}
	img, err := h.svc.Get(r.Context(), p.UserID, r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !h.svc.Enabled() {
		platform.WriteError(w, r, NotConfigured())
		return
	}
	still := false
	if v := r.URL.Query().Get("still"); v != "" {
		if still, err = strconv.ParseBool(v); err != nil {
			platform.WriteError(w, r, platform.Validation("invalid query",
				platform.FieldError{Field: "still", Detail: "must be true or false"}))
			return
		}
	}
	etag := img.ETag(still)
	if platform.IfNoneMatchSatisfied(r.Header.Get("If-None-Match"), etag) {
		contentHeaders(w, etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}

	c, err := h.svc.Open(r.Context(), img, still)
	if err != nil {
		h.failContent(w, r, img, err)
		return
	}
	defer func() { _ = c.Body.Close() }()
	// Wait for the first byte, so a bucket that fails at once is still a 503.
	body := bufio.NewReaderSize(c.Body, 32<<10)
	if _, err := body.Peek(1); err != nil {
		h.failContent(w, r, img, unavailable(err))
		return
	}
	rc := http.NewResponseController(w)
	if c.WriteTimeout > 0 {
		// Not supported by every writer, where there is no connection to stall.
		_ = rc.SetWriteDeadline(time.Now().Add(c.WriteTimeout))
	}
	contentHeaders(w, etag)
	w.Header().Set("Content-Type", string(img.MediaType))
	// A declared length makes a body cut short an error for the client: the
	// server closes the connection instead of ending the response.
	w.Header().Set("Content-Length", strconv.FormatInt(c.Size, 10))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, body); err != nil {
		if r.Context().Err() == nil {
			h.logger.ErrorContext(r.Context(), "images: content cut short",
				slog.String("image_id", img.ID.String()), slog.String("error", err.Error()))
		}
		return
	}
	// The server does not reset a handler's deadline for the next request on
	// the connection, so write what is buffered under it and then clear it.
	if c.WriteTimeout > 0 && rc.Flush() == nil {
		_ = rc.SetWriteDeadline(time.Time{})
	}
}

// contentHeaders are the headers of every successful content response.
func contentHeaders(w http.ResponseWriter, etag string) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cache-Control", "private, no-cache")
	platform.SetETag(w, etag)
}

func (h *Handler) failContent(w http.ResponseWriter, r *http.Request, img Image, err error) {
	if errors.Is(err, ErrFileMissing) {
		h.logger.ErrorContext(r.Context(), "images: file missing from the bucket",
			slog.String("image_id", img.ID.String()), slog.String("error", err.Error()))
		platform.WriteError(w, r, platform.NotFound("no such resource"))
		return
	}
	if errors.Is(err, ErrBusy) {
		w.Header().Set("Retry-After", "5")
	}
	h.fail(w, r, err)
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	var p *platform.Problem
	switch {
	case errors.Is(err, ErrNotFound):
		err = platform.NotFound("no such resource")
	case !errors.As(err, &p):
		// The cause stays in the log; the client gets an opaque 500.
		h.logger.ErrorContext(r.Context(), "images: request failed", slog.String("error", err.Error()))
	case p.Status == http.StatusServiceUnavailable:
		h.logger.ErrorContext(r.Context(), "images: storage unavailable", slog.String("error", err.Error()))
	}
	platform.WriteError(w, r, err)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
