// SPDX-License-Identifier: Apache-2.0

package imagefile

import "encoding/binary"

// VP8X feature flags.
const (
	webpAnimation   = 0x02
	webpEXIF        = 0x08
	webpAlpha       = 0x10
	webpICC         = 0x20
	webpHeaderBytes = 10
	vp8lSignature   = 0x2F
)

func appendRIFFChunk(out []byte, kind string, data []byte) []byte {
	out = append(out, kind...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data))) //nolint:gosec // G115: read from a 32-bit size
	out = append(out, data...)
	if len(data)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

func uint24(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }

// vp8Size reads the dimensions from the key frame header of lossy image data.
func vp8Size(d []byte) (int, int, error) {
	if len(d) < 10 || d[0]&1 != 0 || string(d[3:6]) != "\x9d\x01\x2a" {
		return 0, 0, invalid("bad WebP image data")
	}
	if first := uint24(d) >> 5; first > len(d)-10 {
		return 0, 0, invalid("truncated WebP image data")
	}
	return int(binary.LittleEndian.Uint16(d[6:]) & 0x3FFF), int(binary.LittleEndian.Uint16(d[8:]) & 0x3FFF), nil
}

// vp8lSize reads the dimensions and alpha hint from lossless image data.
func vp8lSize(d []byte) (w, h int, alpha bool, err error) {
	if len(d) < 5 || d[0] != vp8lSignature || d[4]>>5 != 0 {
		return 0, 0, false, invalid("bad WebP lossless data")
	}
	bits := binary.LittleEndian.Uint32(d[1:])
	return int(bits&0x3FFF) + 1, int(bits>>14&0x3FFF) + 1, bits>>28&1 == 1, nil
}

type webpParts struct {
	header, icc, alpha, exif, image []byte
	lossless                        bool
}

// readWebPChunks collects the parts of the RIFF body that matter. Other chunks,
// XMP among them, are skipped.
func readWebPChunks(body []byte) (webpParts, error) {
	var p webpParts
	for first := true; len(body) > 0; first = false {
		if len(body) < 8 {
			return p, invalid("truncated WebP chunk")
		}
		kind := string(body[:4])
		n := uint64(binary.LittleEndian.Uint32(body[4:]))
		if n > uint64(len(body)-8) { //nolint:gosec // G115: len(body) >= 8 here
			return p, invalid("truncated WebP chunk")
		}
		size := int(n) //nolint:gosec // G115: n is at most len(body)
		data := body[8 : 8+size]
		// Chunks are padded to even sizes; the last pad byte may be missing.
		body = body[min(8+size+size&1, len(body)):]

		switch kind {
		case "VP8X":
			if !first || len(data) != webpHeaderBytes {
				return p, invalid("bad WebP header")
			}
			p.header = data
		case "ANIM", "ANMF":
			return p, invalid("animated WebP")
		case "VP8 ", "VP8L":
			if p.image != nil {
				return p, invalid("WebP holds more than one image")
			}
			p.image, p.lossless = data, kind == "VP8L"
		case "ALPH":
			if p.header == nil || p.alpha != nil || p.image != nil || len(data) == 0 {
				return p, invalid("misplaced WebP alpha")
			}
			p.alpha = data
		case "ICCP":
			if p.icc == nil && len(data) > 0 {
				p.icc = data
			}
		case "EXIF":
			if p.exif == nil {
				p.exif = data
			}
		}
	}
	if p.image == nil {
		return p, invalid("WebP has no image data")
	}
	if p.lossless && p.alpha != nil {
		return p, invalid("misplaced WebP alpha")
	}
	return p, nil
}

func cleanWebP(data []byte) (File, error) {
	size := uint64(binary.LittleEndian.Uint32(data[4:]))
	if size < 4 || size > uint64(len(data)-8) { //nolint:gosec // G115: Clean saw 12 bytes
		return File{}, invalid("truncated WebP")
	}
	p, err := readWebPChunks(data[12 : 8+int(size)]) //nolint:gosec // G115: size is at most len(data) // anything after is dropped
	if err != nil {
		return File{}, err
	}

	var w, h int
	var alpha bool
	if p.lossless {
		w, h, alpha, err = vp8lSize(p.image)
	} else {
		w, h, err = vp8Size(p.image)
	}
	if err != nil {
		return File{}, err
	}
	if err := checkSides(w, h); err != nil {
		return File{}, err
	}
	if p.header != nil {
		if p.header[0]&webpAnimation != 0 {
			return File{}, invalid("animated WebP")
		}
		if uint24(p.header[4:])+1 != w || uint24(p.header[7:])+1 != h {
			return File{}, invalid("WebP canvas and image sizes differ")
		}
		alpha = alpha || p.header[0]&webpAlpha != 0
	}

	upright := orientation(p.exif)
	out := append(make([]byte, 0, len(data)), "RIFF\x00\x00\x00\x00WEBP"...)
	// The extended header is needed only to announce extra chunks.
	if p.icc != nil || p.alpha != nil || upright != 1 {
		var header [webpHeaderBytes]byte
		if p.icc != nil {
			header[0] |= webpICC
		}
		if alpha || p.alpha != nil {
			header[0] |= webpAlpha
		}
		if upright != 1 {
			header[0] |= webpEXIF
		}
		copy(header[4:7], binary.LittleEndian.AppendUint32(nil, uint32(w-1))) //nolint:gosec // G115: 0 to MaxSide-1
		copy(header[7:], binary.LittleEndian.AppendUint32(nil, uint32(h-1)))  //nolint:gosec // G115: 0 to MaxSide-1
		out = appendRIFFChunk(out, "VP8X", header[:])
	}
	if p.icc != nil {
		out = appendRIFFChunk(out, "ICCP", p.icc)
	}
	if p.alpha != nil {
		out = appendRIFFChunk(out, "ALPH", p.alpha)
	}
	kind := "VP8 "
	if p.lossless {
		kind = "VP8L"
	}
	out = appendRIFFChunk(out, kind, p.image)
	if upright != 1 {
		out = appendRIFFChunk(out, "EXIF", orientationTIFF(upright))
	}
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8)) //nolint:gosec // G115: no more than the input plus a header
	return File{Type: WebP, Width: w, Height: h, Frames: 1, Orientation: upright, Data: out}, nil
}
