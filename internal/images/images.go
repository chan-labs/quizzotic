// SPDX-License-Identifier: Apache-2.0

package images

import (
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/imagefile"
)

// State is where an image is in its life.
type State string

const (
	// StatePending: the row exists and the file may not be in the bucket yet.
	StatePending State = "pending"
	// StateReady: the file is in the bucket. Only ready images can be
	// referenced, and only they are visible through the API.
	StateReady State = "ready"
	// StateDeleting: collection is removing the file and then the row. Such an
	// image is never reused.
	StateDeleting State = "deleting"
)

// Image is one uploaded file. Everything but State and UnreferencedSince is
// immutable.
type Image struct {
	ID      domain.ID
	OwnerID domain.ID
	// SHA256 is the lower-case hex hash of the stored (rewritten) file.
	SHA256    string
	MediaType imagefile.MediaType
	// Bytes is the size of the stored file.
	Bytes int64
	// Width and Height are the stored pixel dimensions, before the file's
	// EXIF orientation is applied.
	Width, Height int
	// Orientation is the EXIF orientation value kept in the file, 1 to 8: 5 to
	// 8 display Width and Height swapped. 0 means unknown (a row stored before
	// it was recorded).
	Orientation int
	// Frames is 1 except for an animated GIF.
	Frames int
	State  State
	// UnreferencedSince starts the grace period before collection: the latest
	// upload of the file, or the release of its last reference. It only
	// matters while nothing references the image. For a pending image it is
	// the latest upload attempt.
	UnreferencedSince time.Time
	CreatedBy         domain.Actor
	CreatedAt         time.Time
}

// Key is the image's object key in the bucket, under the configured prefix.
func (i Image) Key() string { return i.OwnerID.String() + "/" + i.ID.String() }

// Animated reports whether the image has a separate still.
func (i Image) Animated() bool { return i.MediaType == imagefile.GIF && i.Frames > 1 }

// DisplaySize is the size the file is shown at, with its orientation applied.
// ok is false when the orientation is unknown.
func (i Image) DisplaySize() (width, height int, ok bool) {
	switch {
	case i.Orientation < 1:
		return 0, 0, false
	case i.Orientation >= 5:
		return i.Height, i.Width, true
	}
	return i.Width, i.Height, true
}

// ETag is the validator of the image's content, or of its still. The hash
// identifies the bytes, which never change.
func (i Image) ETag(still bool) string {
	if still && i.Animated() {
		return `"` + i.SHA256 + `-still"`
	}
	return `"` + i.SHA256 + `"`
}
