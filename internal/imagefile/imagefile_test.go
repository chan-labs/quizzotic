// SPDX-License-Identifier: Apache-2.0

package imagefile

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"slices"
	"testing"
)

const limit = 5 << 20

// clean runs Clean, expecting success, and checks what holds for every result.
func clean(t testing.TB, data []byte) File {
	t.Helper()
	input := bytes.Clone(data)
	f, err := Clean(data, limit)
	if err != nil {
		t.Fatalf("Clean: %v", err)
	}
	if !bytes.Equal(input, data) {
		t.Fatal("Clean changed its input")
	}
	again, err := Clean(f.Data, limit)
	if err != nil {
		t.Fatalf("Clean of cleaned file: %v", err)
	}
	if !bytes.Equal(again.Data, f.Data) || again.Type != f.Type || again.Width != f.Width ||
		again.Height != f.Height || again.Frames != f.Frames || again.Orientation != f.Orientation {
		t.Fatalf("cleaning is not stable:\n%q\n%q", f.Data, again.Data)
	}
	return f
}

func wantErr(t testing.TB, data []byte, want error) {
	t.Helper()
	if f, err := Clean(data, limit); !errors.Is(err, want) {
		t.Fatalf("Clean = %+v, %v; want %v", f, err, want)
	}
}

func samePixels(t testing.TB, a, b image.Image) {
	t.Helper()
	if a.Bounds() != b.Bounds() {
		t.Fatalf("bounds %v, want %v", b.Bounds(), a.Bounds())
	}
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			ar, ag, ab, aa := a.At(x, y).RGBA()
			br, bg, bb, ba := b.At(x, y).RGBA()
			if ar != br || ag != bg || ab != bb || aa != ba {
				t.Fatalf("pixel %d,%d differs", x, y)
			}
		}
	}
}

// sameDecode checks that the standard library reads the same pictures from the
// cleaned file as from the original.
func sameDecode(t testing.TB, original, cleaned []byte) {
	t.Helper()
	switch {
	case bytes.HasPrefix(original, []byte(pngSignature)), bytes.HasPrefix(original, []byte{0xFF, markerSOI}):
		a, _, err := image.Decode(bytes.NewReader(original))
		if err != nil {
			return
		}
		b, _, err := image.Decode(bytes.NewReader(cleaned))
		if err != nil {
			t.Fatalf("cleaned file does not decode: %v", err)
		}
		samePixels(t, a, b)
	case isGIF(original):
		a, err := gif.DecodeAll(bytes.NewReader(original))
		if err != nil {
			return
		}
		b, err := gif.DecodeAll(bytes.NewReader(cleaned))
		if err != nil {
			t.Fatalf("cleaned file does not decode: %v", err)
		}
		if len(a.Image) != len(b.Image) || !slices.Equal(a.Delay, b.Delay) || !slices.Equal(a.Disposal, b.Disposal) {
			t.Fatalf("animation differs: %v %v, want %v %v", b.Delay, b.Disposal, a.Delay, a.Disposal)
		}
		for i := range a.Image {
			samePixels(t, a.Image[i], b.Image[i])
		}
	}
}

func TestFormats(t *testing.T) {
	t.Parallel()
	types := map[string]MediaType{
		"png": PNG, "png paletted": PNG, "jpeg": JPEG, "gif": GIF,
		"webp lossy": WebP, "webp lossless": WebP, "webp extended": WebP,
	}
	for name, data := range samples(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := clean(t, data)
			width, height, frames := 4, 3, 1
			if f.Type == GIF {
				width, height, frames = 6, 5, 3
			}
			if f.Type != types[name] || f.Width != width || f.Height != height || f.Frames != frames || f.Orientation != 1 {
				t.Fatalf("got %s %d×%d, %d frames, orientation %d", f.Type, f.Width, f.Height, f.Frames, f.Orientation)
			}
			sameDecode(t, data, f.Data)
			// These fixtures carry nothing to drop.
			if f.Type != GIF && !bytes.Equal(f.Data, data) {
				t.Fatalf("an already clean file changed:\n%q\n%q", data, f.Data)
			}
		})
	}
}

func TestTruncated(t *testing.T) {
	t.Parallel()
	for name, data := range samples(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data = clean(t, data).Data
			for n := range data {
				// A missing final WebP pad byte is covered by the RIFF size.
				if _, err := Clean(data[:n], limit); !errors.Is(err, ErrInvalid) && !errors.Is(err, ErrUnsupportedType) {
					t.Fatalf("first %d of %d bytes: %v", n, len(data), err)
				}
			}
		})
	}
}

func TestUnsupportedType(t *testing.T) {
	t.Parallel()
	for _, data := range []string{
		"", "hello", "BM\x00\x00\x00\x00", `<svg xmlns="http://www.w3.org/2000/svg"/>`,
		"RIFF\x04\x00\x00\x00WAVE", "GIF90a\x01\x00\x01\x00", "\x89PNG", "\xff\xd8",
	} {
		wantErr(t, []byte(data), ErrUnsupportedType)
	}
}

func TestByteLimit(t *testing.T) {
	t.Parallel()
	for name, data := range samples(t) {
		if _, err := Clean(data, int64(len(data))); err != nil {
			t.Errorf("%s at the limit: %v", name, err)
		}
		_, err := Clean(data, int64(len(data))-1)
		if !errors.Is(err, ErrTooLarge) || errors.Is(err, ErrInvalid) {
			t.Errorf("%s over the limit: %v", name, err)
		}
	}
}

func TestSideLimit(t *testing.T) {
	t.Parallel()
	build := map[string]func(w, h int) []byte{
		"png":  func(w, h int) []byte { return pngBytes(t, image.NewGray(image.Rect(0, 0, w, h))) },
		"jpeg": func(w, h int) []byte { return jpegBytes(t, w, h) },
		"gif":  func(w, h int) []byte { return rawGIF(w, h, 1) },
		"webp lossy": func(w, h int) []byte {
			return webpFile(riff("VP8 ", vp8Data(t, w, h)))
		},
		"webp lossless": func(w, h int) []byte {
			return webpFile(riff("VP8L", vp8lData(t, w, h)))
		},
	}
	for name, make := range build {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, size := range [][2]int{{MaxSide, 1}, {1, MaxSide}} {
				if f := clean(t, make(size[0], size[1])); f.Width != size[0] || f.Height != size[1] {
					t.Fatalf("got %d×%d, want %v", f.Width, f.Height, size)
				}
			}
			wantErr(t, make(MaxSide+1, 1), ErrInvalid)
			wantErr(t, make(1, MaxSide+1), ErrInvalid)
		})
	}
}

func TestGIFLimits(t *testing.T) {
	t.Parallel()
	if f := clean(t, rawGIF(2, 2, MaxFrames)); f.Frames != MaxFrames {
		t.Fatalf("frames = %d", f.Frames)
	}
	wantErr(t, rawGIF(2, 2, MaxFrames+1), ErrInvalid)

	// 1000×1000×100 is exactly the pixel limit, whatever size the frames are.
	clean(t, rawGIF(1000, 1000, 100))
	wantErr(t, rawGIF(1000, 1000, 101), ErrInvalid)
	clean(t, rawGIF(MaxSide, MaxSide, 5))
	wantErr(t, rawGIF(MaxSide, MaxSide, 6), ErrInvalid)
}

// withOrientation returns each format that carries EXIF, holding the block.
func withOrientation(t testing.TB, exif []byte) map[string][]byte {
	t.Helper()
	return map[string][]byte{
		"png":  pngWith(pngBytes(t, gradient(4, 3)), pngChunkBytes("eXIf", exif)),
		"jpeg": jpegWith(jpegBytes(t, 4, 3), segment(markerAPP1, exifPrefix+string(exif))),
		"webp": webpFile(vp8x(webpEXIF, 4), riff("VP8 ", vp8Data(t, 4, 3)), riff("EXIF", exif)),
		"webp prefixed": webpFile(vp8x(webpEXIF, 4), riff("VP8L", vp8lData(t, 4, 3)),
			riff("EXIF", concat([]byte(exifPrefix), exif))),
	}
}

func TestOrientationKeptAndLocationRemoved(t *testing.T) {
	t.Parallel()
	for _, order := range []binary.AppendByteOrder{binary.BigEndian, binary.LittleEndian} {
		for o := 1; o <= 8; o++ {
			for name, data := range withOrientation(t, exifBlock(order, o)) {
				f := clean(t, data)
				if f.Orientation != o {
					t.Fatalf("%s %v: orientation %d, want %d", name, order, f.Orientation, o)
				}
				if bytes.Contains(f.Data, []byte(secret)) {
					t.Fatalf("%s: location kept", name)
				}
				sameDecode(t, data, f.Data)
				// What is left is exactly the minimal block, or no EXIF.
				if o == 1 {
					if bytes.Contains(f.Data, []byte("MM\x00*")) || bytes.Contains(f.Data, []byte("II*\x00")) {
						t.Fatalf("%s: EXIF kept for an upright image", name)
					}
				} else if !bytes.Contains(f.Data, orientationTIFF(o)) {
					t.Fatalf("%s: no orientation block", name)
				}
			}
		}
	}
}

func TestBadEXIFIsDropped(t *testing.T) {
	t.Parallel()
	for _, exif := range []string{
		"", "II*\x00", "XX*\x00\x08\x00\x00\x00", "II*\x00\xff\xff\xff\xff", "MM\x00*\x00\x00\x00\x08\xff\xff",
		string(exifBlock(binary.BigEndian, 9)), string(exifBlock(binary.BigEndian, 0)),
		"MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x04\x00\x00\x00\x01\x00\x00\x00\x06",
	} {
		for name, data := range withOrientation(t, []byte(exif+secret)) {
			if f := clean(t, data); f.Orientation != 1 || bytes.Contains(f.Data, []byte(secret)) {
				t.Errorf("%s %q: orientation %d, data %q", name, exif, f.Orientation, f.Data)
			}
		}
	}
}

func TestPNGStripsMetadata(t *testing.T) {
	t.Parallel()
	base := pngBytes(t, gradient(4, 3))
	profile := pngChunkBytes("iCCP", []byte("icc\x00\x00profile"))
	noisy := concat(pngWith(base, profile,
		pngChunkBytes("tEXt", []byte("Comment\x00"+secret)),
		pngChunkBytes("zTXt", []byte(secret)),
		pngChunkBytes("iTXt", []byte("XML:com.adobe.xmp\x00"+secret)),
		pngChunkBytes("tIME", []byte(secret)),
		pngChunkBytes("vpAg", []byte(secret)),
		pngChunkBytes("iCCP", []byte(secret)), // a second profile
	), []byte(secret))
	f := clean(t, noisy)
	if !bytes.Equal(f.Data, pngWith(base, profile)) {
		t.Fatalf("got %q", f.Data)
	}
}

func TestPNGRejects(t *testing.T) {
	t.Parallel()
	base := pngBytes(t, gradient(4, 3))
	header := func(mutate func(d []byte)) []byte {
		d := bytes.Clone(base[16:29])
		mutate(d)
		return concat(base[:8], pngChunkBytes("IHDR", d), base[33:])
	}
	badSum := bytes.Clone(base)
	badSum[len(badSum)-13]++ // the last byte of the pixel data's checksum
	badAncillary := pngChunkBytes("tEXt", []byte("a\x00b"))
	badAncillary[len(badAncillary)-1]++
	end := len(base) - 12

	cases := map[string][]byte{
		"animation control":    pngWith(base, pngChunkBytes("acTL", make([]byte, 8))),
		"animation frame":      pngWith(base, pngChunkBytes("fcTL", make([]byte, 26))),
		"animation data":       concat(base[:end], pngChunkBytes("fdAT", make([]byte, 8)), base[end:]),
		"checksum":             badSum,
		"ancillary checksum":   pngWith(base, badAncillary),
		"critical chunk":       pngWith(base, pngChunkBytes("ZZZZ", nil)),
		"chunk type":           pngWith(base, pngChunkBytes("12ab", nil)),
		"second header":        pngWith(base, base[8:33]),
		"no header":            concat(base[:8], base[33:]),
		"short header":         concat(base[:8], pngChunkBytes("IHDR", make([]byte, 12)), base[33:]),
		"zero width":           header(func(d []byte) { copy(d, []byte{0, 0, 0, 0}) }),
		"huge width":           header(func(d []byte) { copy(d, []byte{255, 255, 255, 255}) }),
		"depth":                header(func(d []byte) { d[8] = 3 }),
		"color type":           header(func(d []byte) { d[9] = 5 }),
		"interlace":            header(func(d []byte) { d[12] = 2 }),
		"missing palette":      header(func(d []byte) { d[9] = pngPalette }),
		"no pixel data":        concat(base[:33], base[end:]),
		"split pixel data":     concat(base[:end], pngChunkBytes("tEXt", nil), pngChunkBytes("IDAT", nil), base[end:]),
		"bad palette length":   pngWith(base, pngChunkBytes("PLTE", make([]byte, 4))),
		"bad transparency":     pngWith(base, pngChunkBytes("tRNS", make([]byte, 5))),
		"end chunk with data":  concat(base[:end], pngChunkBytes("IEND", []byte{1})),
		"length past the file": concat(base[:8], []byte{255, 255, 255, 255}, base[12:]),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wantErr(t, data, ErrInvalid)
		})
	}
}

func TestJPEGStripsMetadata(t *testing.T) {
	t.Parallel()
	base := jpegBytes(t, 4, 3)
	jfif := jfifID + "\x01\x02\x00\x00\x48\x00\x48"
	profile := segment(markerAPP2, iccID+"\x01\x01profile")
	adobe := adobeID + "\x00\x64\x80\x00\x00\x00\x01"
	noisy := jpegWith(base,
		segment(markerAPP0, jfif+"\x01\x01"+secret), // with a thumbnail
		segment(markerAPP0, "JFXX\x00"+secret),
		segment(markerAPP1, "http://ns.adobe.com/xap/1.0/\x00"+secret),
		profile,
		segment(markerAPP2, "MPF\x00"+secret),
		segment(markerAPP14, adobe+secret),
		segment(markerCOM, secret),
		segment(markerAPP15, secret),
		segment(markerAPP1, exifPrefix+string(exifBlock(binary.BigEndian, 1))),
		segment(markerAPP1, exifPrefix+string(exifBlock(binary.BigEndian, 6))), // only the first counts
		[]byte{0xFF, 0xFF, markerTEM},                                          // fill bytes and a bare marker
	)
	noisy = concat(noisy, []byte(secret), base) // trailing data, such as a second picture
	f := clean(t, noisy)
	want := jpegWith(base, segment(markerAPP0, jfif+"\x00\x00"), profile, segment(markerAPP14, adobe))
	if !bytes.Equal(f.Data, want) || f.Orientation != 1 {
		t.Fatalf("got %q, orientation %d", f.Data, f.Orientation)
	}
	sameDecode(t, noisy, f.Data)
}

// The scan data of a progressive JPEG holds stuffed bytes, restart markers and
// tables between scans; all of it must survive.
func TestJPEGScans(t *testing.T) {
	t.Parallel()
	frame := segment(markerSOF2, "\x08\x00\x03\x00\x04\x01\x01\x11\x00")
	scan := concat(segment(markerSOS, "\x01\x01\x00\x00\x3f\x00"), []byte{1, 0xFF, 0x00, 2, 0xFF, markerRST0, 3})
	data := concat([]byte{0xFF, markerSOI}, frame, scan, segment(markerDHT, "table"), scan,
		[]byte{0xFF, 0xFF, markerEOI})
	want := concat([]byte{0xFF, markerSOI}, frame, scan, segment(markerDHT, "table"), scan, []byte{0xFF, markerEOI})
	if f := clean(t, data); !bytes.Equal(f.Data, want) || f.Width != 4 || f.Height != 3 {
		t.Fatalf("got %d×%d %x", f.Width, f.Height, f.Data)
	}
}

func TestJPEGRejects(t *testing.T) {
	t.Parallel()
	soi, eoi := []byte{0xFF, markerSOI}, []byte{0xFF, markerEOI}
	frame := segment(markerSOF0, "\x08\x00\x03\x00\x04\x01\x01\x11\x00")
	scan := concat(segment(markerSOS, "\x01\x01\x00\x00\x3f\x00"), []byte{1, 2})
	clean(t, concat(soi, frame, scan, eoi))
	cases := map[string][]byte{
		"no frame":             concat(soi, scan, eoi),
		"no scan":              concat(soi, frame, eoi),
		"two frames":           concat(soi, frame, frame, scan, eoi),
		"short frame":          concat(soi, segment(markerSOF0, "\x08\x00\x03"), scan, eoi),
		"zero height":          concat(soi, segment(markerSOF0, "\x08\x00\x00\x00\x04\x01\x01\x11\x00"), scan, eoi),
		"bad scan header":      concat(soi, frame, segment(markerSOS, "\x02\x01\x00"), eoi),
		"no end":               concat(soi, frame, scan),
		"hierarchical":         concat(soi, segment(0xDE, "x"), frame, scan, eoi),
		"second start":         concat(soi, soi, frame, scan, eoi),
		"restart outside scan": concat(soi, []byte{0xFF, markerRST0}, frame, scan, eoi),
		"junk between":         concat(soi, frame, []byte{7}, scan, eoi),
		"short length":         concat(soi, []byte{0xFF, markerCOM, 0, 1}, frame, scan, eoi),
		"long length":          concat(soi, []byte{0xFF, markerCOM, 255, 255}, frame, scan, eoi),
		"fill to the end":      concat(soi, []byte{0xFF, 0xFF, 0xFF}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wantErr(t, data, ErrInvalid)
		})
	}
}

func TestWebPStripsMetadata(t *testing.T) {
	t.Parallel()
	img := riff("VP8 ", vp8Data(t, 4, 3))
	noisy := concat(webpFile(vp8x(webpEXIF|0x04|0xC1, 4), img, riff("XMP ", []byte(secret)),
		riff("EXIF", exifBlock(binary.LittleEndian, 1)), riff("junk", []byte(secret))), []byte(secret))
	// Nothing left needs the extended header.
	if f := clean(t, noisy); !bytes.Equal(f.Data, webpFile(img)) {
		t.Fatalf("got %q", f.Data)
	}
}

func TestWebPRejects(t *testing.T) {
	t.Parallel()
	img := riff("VP8 ", vp8Data(t, 4, 3))
	lossless := riff("VP8L", vp8lData(t, 4, 3))
	badKey := vp8Data(t, 4, 3)
	badKey[0] |= 1
	longPartition := vp8Data(t, 4, 3)
	longPartition[2] = 0xFF
	cases := map[string][]byte{
		"animation flag":    webpFile(vp8x(webpAnimation, 4), img),
		"animation":         webpFile(vp8x(webpAnimation, 4), riff("ANIM", make([]byte, 6)), riff("ANMF", make([]byte, 16))),
		"animation chunk":   webpFile(vp8x(0, 4), img, riff("ANMF", make([]byte, 16))),
		"no image":          webpFile(vp8x(0, 4)),
		"two images":        webpFile(img, img),
		"header not first":  webpFile(img, vp8x(0, 4)),
		"short header":      webpFile(riff("VP8X", make([]byte, 9)), img),
		"canvas mismatch":   webpFile(vp8x(0, 5), img),
		"alpha alone":       webpFile(riff("ALPH", []byte{1}), img),
		"alpha after image": webpFile(vp8x(0, 4), img, riff("ALPH", []byte{1})),
		"alpha, lossless":   webpFile(vp8x(0, 4), riff("ALPH", []byte{1}), lossless),
		"not a key frame":   webpFile(riff("VP8 ", badKey)),
		"partition":         webpFile(riff("VP8 ", longPartition)),
		"short image":       webpFile(riff("VP8 ", []byte("x"))),
		"bad lossless":      webpFile(riff("VP8L", []byte("xxxxx"))),
		"zero size":         webpFile(riff("VP8 ", vp8Data(t, 0, 3))),
		"chunk past RIFF":   webpFile([]byte("VP8 \xff\xff\xff\xff")),
		"trailing in RIFF":  webpFile(img, []byte("abc")),
		"small RIFF size":   []byte("RIFF\x03\x00\x00\x00WEBP"),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wantErr(t, data, ErrInvalid)
		})
	}
}

func TestGIFStripsMetadata(t *testing.T) {
	t.Parallel()
	base := gifBytes(t, 2)
	f := clean(t, base)
	profile := concat([]byte{0x21, 0xFF, 11}, []byte("ICCRGBG1012"), []byte{3, 1, 2, 3, 0})
	comment := concat([]byte{0x21, 0xFE, byte(len(secret))}, []byte(secret), []byte{0})
	xmp := concat([]byte{0x21, 0xFF, 11}, []byte("XMP DataXMP"), []byte{byte(len(secret))}, []byte(secret), []byte{0})
	text := concat([]byte{0x21, 0xF9, 4, 0, 1, 0, 0, 0, 0x21, 0x01, 12}, make([]byte, 12),
		[]byte{byte(len(secret))}, []byte(secret), []byte{0})
	head := 13 + colorTable(base[10])
	noisy := concat(base[:head], comment, xmp, text, profile, base[head:], []byte(secret))

	got := clean(t, noisy)
	if want := concat(f.Data[:head], profile, f.Data[head:]); !bytes.Equal(got.Data, want) {
		t.Fatalf("got %q\nwant %q", got.Data, want)
	}
	all, err := gif.DecodeAll(bytes.NewReader(got.Data))
	if err != nil || all.LoopCount != 3 || len(all.Image) != 2 {
		t.Fatalf("decode: %v %+v", err, all)
	}
}

func TestGIFLooping(t *testing.T) {
	t.Parallel()
	once := rawGIF(2, 2, 2)
	f := clean(t, once)
	if !bytes.Equal(f.Data, once) {
		t.Fatalf("got %q, want no loop added", f.Data)
	}
	head := 13 + 6
	for _, id := range []string{"NETSCAPE2.0", "ANIMEXTS1.0"} {
		loop := concat([]byte{0x21, 0xFF, 11}, []byte(id), []byte{3, 1, 0, 0, 0})
		got := clean(t, concat(once[:head], loop, once[head:]))
		all, err := gif.DecodeAll(bytes.NewReader(got.Data))
		if err != nil || all.LoopCount != 0 || !bytes.Contains(got.Data, []byte("NETSCAPE2.0")) {
			t.Fatalf("%s: %v, loop %d", id, err, all.LoopCount)
		}
	}
}

func TestGIFRejects(t *testing.T) {
	t.Parallel()
	base := rawGIF(2, 2, 1)
	const head = 19
	set := func(i int, v byte) []byte {
		b := bytes.Clone(base)
		b[i] = v
		return b
	}
	cases := map[string][]byte{
		"no frames":         concat(base[:head], []byte{0x3B}),
		"no trailer":        base[:len(base)-1],
		"zero canvas":       set(6, 0),
		"empty frame":       set(head+5, 0),
		"frame outside":     set(head+1, 2),
		"no color table":    concat(base[:10], []byte{0, 0, 0}, base[head:]),
		"code size":         set(head+10, 12),
		"no image data":     set(head+11, 0),
		"unknown block":     set(head, 0x99),
		"bad control block": concat(base[:head], []byte{0x21, 0xF9, 2, 0, 0, 0}, base[head:]),
		"cut table":         base[:15],
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wantErr(t, data, ErrInvalid)
		})
	}
}

func TestFirstFrame(t *testing.T) {
	t.Parallel()
	animated := clean(t, gifBytes(t, 3)).Data
	still, err := FirstFrame(animated)
	if err != nil {
		t.Fatal(err)
	}
	f := clean(t, still)
	if f.Frames != 1 || f.Width != 6 || f.Height != 5 || bytes.Contains(still, []byte("NETSCAPE")) {
		t.Fatalf("got %+v", f)
	}
	want, err := gif.DecodeAll(bytes.NewReader(animated))
	if err != nil {
		t.Fatal(err)
	}
	got, err := gif.DecodeAll(bytes.NewReader(still))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Image) != 1 || got.Config.Width != 6 || got.Config.Height != 5 {
		t.Fatalf("got %d frames on %d×%d", len(got.Image), got.Config.Width, got.Config.Height)
	}
	samePixels(t, want.Image[0], got.Image[0])
	if _, _, _, a := got.Image[0].At(2, 2).RGBA(); a != 0 {
		t.Fatal("transparency lost")
	}
	if again, err := FirstFrame(still); err != nil || !bytes.Equal(again, still) {
		t.Fatalf("not stable: %v", err)
	}
}

func TestFirstFrameKeepsProfile(t *testing.T) {
	t.Parallel()
	base := rawGIF(2, 2, 2)
	profile := concat([]byte{0x21, 0xFF, 11}, []byte("ICCRGBG1012"), []byte{1, 9, 0})
	still, err := FirstFrame(concat(base[:19], profile, base[19:]))
	if err != nil || !bytes.Contains(still, profile) {
		t.Fatalf("%v %q", err, still)
	}
}

func TestFirstFrameRejects(t *testing.T) {
	t.Parallel()
	if _, err := FirstFrame(pngBytes(t, gradient(1, 1))); !errors.Is(err, ErrUnsupportedType) {
		t.Errorf("PNG: %v", err)
	}
	if _, err := FirstFrame([]byte("GIF89a")); !errors.Is(err, ErrInvalid) {
		t.Errorf("truncated: %v", err)
	}
}

// Color types and depths the standard encoder writes all survive.
func TestPNGColorModels(t *testing.T) {
	t.Parallel()
	r := image.Rect(0, 0, 3, 3)
	for _, img := range []image.Image{
		image.NewGray(r), image.NewGray16(r), image.NewNRGBA(r), image.NewRGBA64(r),
		image.NewPaletted(r, color.Palette{color.White, color.Black, color.Transparent}),
	} {
		data := pngBytes(t, img)
		f := clean(t, data)
		if _, err := png.Decode(bytes.NewReader(f.Data)); err != nil {
			t.Fatalf("%T: %v", img, err)
		}
		sameDecode(t, data, f.Data)
	}
	var gray bytes.Buffer
	if err := jpeg.Encode(&gray, image.NewGray(r), nil); err != nil {
		t.Fatal(err)
	}
	sameDecode(t, gray.Bytes(), clean(t, gray.Bytes()).Data)
}
