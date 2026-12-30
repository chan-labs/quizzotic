// SPDX-License-Identifier: Apache-2.0

package imagefile

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

// decodeSmall bounds the pictures the fuzz targets hand to the standard
// decoders, which do read pixels.
const decodeSmall = 1 << 16

func addSeeds(f *testing.F) {
	f.Helper()
	for _, data := range samples(f) {
		f.Add(data)
	}
	for _, data := range withOrientation(f, exifBlock(binary.LittleEndian, 6)) {
		f.Add(data)
	}
}

func checkClean(t *testing.T, data []byte) {
	t.Helper()
	got, err := Clean(data, limit)
	if err != nil {
		if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrUnsupportedType) && !errors.Is(err, ErrTooLarge) {
			t.Fatalf("untyped error: %v", err)
		}
		return
	}
	if got.Width < 1 || got.Width > MaxSide || got.Height < 1 || got.Height > MaxSide ||
		got.Frames < 1 || got.Frames > MaxFrames || got.Orientation < 1 || got.Orientation > 8 {
		t.Fatalf("out of range: %+v", got)
	}
	// An orientation block may be a few bytes longer than the one it replaces.
	if len(got.Data) > len(data)+64 {
		t.Fatalf("grew from %d to %d bytes", len(data), len(got.Data))
	}
	f := clean(t, data)
	if f.Width*f.Height*f.Frames > decodeSmall {
		return
	}
	sameDecode(t, data, f.Data)
}

func FuzzClean(f *testing.F) {
	addSeeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		checkClean(t, data)
		if repaired := repairPNG(data); repaired != nil {
			checkClean(t, repaired)
		}
	})
}

func FuzzFirstFrame(f *testing.F) {
	addSeeds(f)
	f.Add(rawGIF(2, 2, 3))
	f.Fuzz(func(t *testing.T, data []byte) {
		still, err := FirstFrame(data)
		if err != nil {
			if !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrUnsupportedType) {
				t.Fatalf("untyped error: %v", err)
			}
			return
		}
		if len(still) > len(data)+64 {
			t.Fatalf("grew from %d to %d bytes", len(data), len(still))
		}
		if got := clean(t, still); got.Frames != 1 {
			t.Fatalf("frames = %d", got.Frames)
		}
		again, err := FirstFrame(still)
		if err != nil || !bytes.Equal(again, still) {
			t.Fatalf("not stable: %v", err)
		}
	})
}
