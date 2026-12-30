// SPDX-License-Identifier: Apache-2.0

// Package imagefile checks uploaded images: it detects the type from the bytes,
// enforces the limits and rewrites the file with only the parts needed to
// display it. It reads each file's structure and never decodes pixels, so its
// time and memory are bounded by the size of the input.
//
// Because pixels are never decoded, damage inside compressed pixel data is not
// detected.
//
// Layer: leaf (pure, performs no I/O).
package imagefile

import (
	"bytes"
	"errors"
	"fmt"
)

// MediaType is the media type of a supported image.
type MediaType string

// The supported types.
const (
	PNG  MediaType = "image/png"
	JPEG MediaType = "image/jpeg"
	WebP MediaType = "image/webp"
	GIF  MediaType = "image/gif"
)

// The fixed limits. The byte limit is configurable, so Clean takes it.
const (
	MaxSide      = 4096
	MaxFrames    = 200
	MaxGIFPixels = 100_000_000 // canvas width × height × frames
)

// The classes of failure. Every error from this package matches exactly one of
// them with errors.Is.
var (
	// ErrUnsupportedType means the bytes are not a PNG, JPEG, WebP or GIF.
	ErrUnsupportedType = errors.New("unsupported image type")
	// ErrTooLarge means the file is over the byte limit.
	ErrTooLarge = errors.New("image over the byte limit")
	// ErrInvalid means the file is truncated, malformed, animated (PNG, WebP)
	// or over one of the fixed limits. The error text says which.
	ErrInvalid = errors.New("invalid image")
)

// File is a checked and rewritten image.
type File struct {
	Type MediaType
	// Width and Height are the stored pixel dimensions (a GIF's canvas), before
	// Orientation is applied: orientations 5 to 8 display them swapped.
	Width, Height int
	// Frames is 1 except for an animated GIF.
	Frames int
	// Orientation is the EXIF orientation value kept in Data, 1 to 8. It is 1
	// (upright) when the file has none, and always for a GIF.
	Orientation int
	// Data is the rewritten file. It does not share memory with the input.
	// Cleaning it again returns the same bytes.
	Data []byte
}

// Clean checks data and returns it rewritten without EXIF (but for the
// orientation value), XMP, comments, unknown parts and trailing data. maxBytes
// is the largest input accepted.
func Clean(data []byte, maxBytes int64) (File, error) {
	if int64(len(data)) > maxBytes {
		return File{}, fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, len(data), maxBytes)
	}
	switch {
	case bytes.HasPrefix(data, []byte(pngSignature)):
		return cleanPNG(data)
	case bytes.HasPrefix(data, []byte{0xFF, markerSOI, 0xFF}):
		return cleanJPEG(data)
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return cleanWebP(data)
	case isGIF(data):
		return cleanGIF(data)
	default:
		return File{}, ErrUnsupportedType
	}
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)
}

func checkSides(w, h int) error {
	if w <= 0 || h <= 0 {
		return invalid("zero width or height")
	}
	if w > MaxSide || h > MaxSide {
		return invalid("%d×%d pixels, a side may be at most %d", w, h, MaxSide)
	}
	return nil
}
