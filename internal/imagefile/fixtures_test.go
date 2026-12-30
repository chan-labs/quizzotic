// SPDX-License-Identifier: Apache-2.0

package imagefile

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"slices"
	"testing"
)

// secret marks metadata that must not survive cleaning.
const secret = "SECRET-LOCATION"

func concat(parts ...[]byte) []byte { return slices.Concat(parts...) }

func gradient(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 40), uint8(y * 40), 7, 255})
		}
	}
	return img
}

func pngBytes(t testing.TB, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegBytes(t testing.TB, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, gradient(w, h), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// gifBytes is a looping, transparent animation whose first frame covers only
// part of the canvas.
func gifBytes(t testing.TB, frames int) []byte {
	t.Helper()
	palette := color.Palette{color.Transparent, color.RGBA{255, 0, 0, 255}, color.RGBA{0, 0, 255, 255}}
	g := &gif.GIF{Config: image.Config{Width: 6, Height: 5, ColorModel: palette}, LoopCount: 3}
	for i := range frames {
		img := image.NewPaletted(image.Rect(1, 1, 4, 3), palette)
		img.Pix[0] = uint8(1 + i%2)
		g.Image = append(g.Image, img)
		g.Delay = append(g.Delay, 10)
		g.Disposal = append(g.Disposal, gif.DisposalPrevious)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// rawGIF is a canvas with n one-pixel frames.
func rawGIF(w, h, n int) []byte {
	b := []byte("GIF89a")
	b = binary.LittleEndian.AppendUint16(b, uint16(w))
	b = binary.LittleEndian.AppendUint16(b, uint16(h))
	b = append(b, 0x80, 0, 0, 0, 0, 0, 255, 255, 255)
	for range n {
		b = append(b, 0x2C, 0, 0, 0, 0, 1, 0, 1, 0, 0, 2, 2, 0x44, 0x01, 0)
	}
	return append(b, 0x3B)
}

func decoded(t testing.TB, b64 string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The image data of 1×1 WebP files, lossless and lossy.
func vp8lData(t testing.TB, w, h int) []byte {
	t.Helper()
	d := bytes.Clone(decoded(t, "LwAAABAHEBERiIj+BwA="))
	bits := binary.LittleEndian.Uint32(d[1:])&0xF0000000 | uint32(w-1) | uint32(h-1)<<14
	binary.LittleEndian.PutUint32(d[1:], bits)
	return d[:13]
}

func vp8Data(t testing.TB, w, h int) []byte {
	t.Helper()
	d := bytes.Clone(decoded(t, "MAEAnQEqAQABAA7A/iWkAANwAAAAAA=="))
	binary.LittleEndian.PutUint16(d[6:], uint16(w))
	binary.LittleEndian.PutUint16(d[8:], uint16(h))
	return d
}

func riff(kind string, data []byte) []byte { return appendRIFFChunk(nil, kind, data) }

func webpFile(chunks ...[]byte) []byte {
	body := concat(chunks...)
	b := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body)+4))
	return concat(b, []byte("WEBP"), body)
}

// vp8x is the extended header of a canvas 3 pixels high.
func vp8x(flags byte, w int) []byte {
	const h = 3
	d := []byte{
		flags, 0, 0, 0,
		byte(w - 1), byte((w - 1) >> 8), byte((w - 1) >> 16),
		byte(h - 1), byte((h - 1) >> 8), byte((h - 1) >> 16),
	}
	return riff("VP8X", d)
}

func pngChunkBytes(kind string, data []byte) []byte { return appendPNGChunk(nil, kind, data) }

// pngWith inserts chunks after the header.
func pngWith(base []byte, chunks ...[]byte) []byte {
	const header = 8 + 25
	return concat(base[:header], concat(chunks...), base[header:])
}

func segment(marker byte, payload string) []byte {
	return appendSegment(nil, marker, []byte(payload))
}

// jpegWith inserts segments after the start marker.
func jpegWith(base []byte, segments ...[]byte) []byte {
	return concat(base[:2], concat(segments...), base[2:])
}

// exifBlock is a TIFF block with an orientation and a GPS entry, followed by
// the location text.
func exifBlock(order binary.AppendByteOrder, o int) []byte {
	mark := "II*\x00"
	if order == binary.BigEndian {
		mark = "MM\x00*"
	}
	b := order.AppendUint32([]byte(mark), 8)
	b = order.AppendUint16(b, 2)
	for _, e := range [][4]int{{tagOrientation, typeShort, 1, o}, {0x8825, 4, 1, 38}} {
		b = order.AppendUint16(b, uint16(e[0]))
		b = order.AppendUint16(b, uint16(e[1]))
		b = order.AppendUint32(b, uint32(e[2]))
		if e[1] == typeShort {
			b = order.AppendUint16(order.AppendUint16(b, uint16(e[3])), 0)
		} else {
			b = order.AppendUint32(b, uint32(e[3]))
		}
	}
	b = order.AppendUint32(b, 0)
	return append(b, secret...)
}

// repairPNG fixes every chunk checksum, so that fuzzing gets past them.
func repairPNG(data []byte) []byte {
	if !bytes.HasPrefix(data, []byte(pngSignature)) {
		return nil
	}
	out := bytes.Clone(data)
	for i := len(pngSignature); i+12 <= len(out); {
		n := int(binary.BigEndian.Uint32(out[i:]))
		if n < 0 || n > len(out)-i-12 {
			break
		}
		binary.BigEndian.PutUint32(out[i+8+n:], crc32.ChecksumIEEE(out[i+4:i+8+n]))
		i += 12 + n
	}
	return out
}

// samples are one small valid file of each form.
func samples(t testing.TB) map[string][]byte {
	t.Helper()
	return map[string][]byte{
		"png":           pngBytes(t, gradient(4, 3)),
		"png paletted":  pngBytes(t, image.NewPaletted(image.Rect(0, 0, 4, 3), color.Palette{color.Transparent, color.Black})),
		"jpeg":          jpegBytes(t, 4, 3),
		"gif":           gifBytes(t, 3),
		"webp lossy":    webpFile(riff("VP8 ", vp8Data(t, 4, 3))),
		"webp lossless": webpFile(riff("VP8L", vp8lData(t, 4, 3))),
		"webp extended": webpFile(vp8x(webpICC|webpAlpha, 4), riff("ICCP", []byte("profile")),
			riff("ALPH", []byte{0, 1, 2}), riff("VP8 ", vp8Data(t, 4, 3))),
	}
}
