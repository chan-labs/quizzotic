// SPDX-License-Identifier: Apache-2.0

package imagefile

import (
	"encoding/binary"
	"hash/crc32"
)

const pngSignature = "\x89PNG\r\n\x1a\n"

// PNG color types.
const (
	pngGray      = 0
	pngRGB       = 2
	pngPalette   = 3
	pngGrayAlpha = 4
	pngRGBA      = 6
)

type pngHeader struct {
	width, height, depth, color int
}

type pngChunk struct {
	kind string
	data []byte
	raw  []byte // length, type, data and checksum
}

// nextPNGChunk splits off the first chunk and verifies its checksum.
func nextPNGChunk(data []byte) (pngChunk, []byte, error) {
	if len(data) < 12 {
		return pngChunk{}, nil, invalid("truncated PNG")
	}
	n := uint64(binary.BigEndian.Uint32(data))
	if n > uint64(len(data)-12) { //nolint:gosec // G115: len(data) >= 12 here
		return pngChunk{}, nil, invalid("truncated PNG chunk")
	}
	end := int(n) + 8 //nolint:gosec // G115: n is at most len(data)
	for _, c := range data[4:8] {
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return pngChunk{}, nil, invalid("bad PNG chunk type")
		}
	}
	if crc32.ChecksumIEEE(data[4:end]) != binary.BigEndian.Uint32(data[end:]) {
		return pngChunk{}, nil, invalid("bad PNG checksum")
	}
	return pngChunk{kind: string(data[4:8]), data: data[8:end], raw: data[:end+4]}, data[end+4:], nil
}

func appendPNGChunk(out []byte, kind string, data []byte) []byte {
	out = binary.BigEndian.AppendUint32(out, uint32(len(data))) //nolint:gosec // G115: only used for the 26-byte EXIF block
	start := len(out)
	out = append(append(out, kind...), data...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[start:]))
}

func parsePNGHeader(data []byte) (pngHeader, error) {
	if len(data) != 13 {
		return pngHeader{}, invalid("bad PNG header")
	}
	w, h := binary.BigEndian.Uint32(data), binary.BigEndian.Uint32(data[4:])
	// Bounded before the conversion, so it cannot overflow a 32-bit int.
	hdr := pngHeader{
		width:  int(min(w, MaxSide+1)),
		height: int(min(h, MaxSide+1)),
		depth:  int(data[8]),
		color:  int(data[9]),
	}
	if err := checkSides(hdr.width, hdr.height); err != nil {
		return pngHeader{}, err
	}
	var ok bool
	switch hdr.color {
	case pngGray:
		ok = hdr.depth == 1 || hdr.depth == 2 || hdr.depth == 4 || hdr.depth == 8 || hdr.depth == 16
	case pngPalette:
		ok = hdr.depth == 1 || hdr.depth == 2 || hdr.depth == 4 || hdr.depth == 8
	case pngRGB, pngGrayAlpha, pngRGBA:
		ok = hdr.depth == 8 || hdr.depth == 16
	}
	// Compression and filter method 0, interlace 0 or 1.
	if !ok || data[10] != 0 || data[11] != 0 || data[12] > 1 {
		return pngHeader{}, invalid("unsupported PNG header")
	}
	return hdr, nil
}

func checkPNGTransparency(hdr pngHeader, n, paletteEntries int) error {
	var ok bool
	switch hdr.color {
	case pngGray:
		ok = n == 2
	case pngRGB:
		ok = n == 6
	case pngPalette:
		ok = paletteEntries > 0 && n <= paletteEntries
	}
	if !ok {
		return invalid("bad PNG transparency chunk")
	}
	return nil
}

func cleanPNG(data []byte) (File, error) {
	first, rest, err := nextPNGChunk(data[len(pngSignature):])
	if err != nil {
		return File{}, err
	}
	if first.kind != "IHDR" {
		return File{}, invalid("PNG does not start with its header")
	}
	hdr, err := parsePNGHeader(first.data)
	if err != nil {
		return File{}, err
	}

	var (
		before    []byte // chunks kept ahead of the pixel data
		pixels    []byte
		seen      = map[string]bool{}
		entries   int // palette size
		pixelSize int
		inPixels  bool // the previous chunk was IDAT
		upright   = 1
	)
	for {
		var c pngChunk
		c, rest, err = nextPNGChunk(rest)
		if err != nil {
			return File{}, err
		}
		if c.kind == "IEND" {
			if len(c.data) != 0 {
				return File{}, invalid("bad PNG end chunk")
			}
			break // anything after it is dropped
		}
		if c.kind == "IDAT" {
			if len(pixels) > 0 && !inPixels {
				return File{}, invalid("PNG pixel data is not contiguous")
			}
			if hdr.color == pngPalette && entries == 0 {
				return File{}, invalid("PNG palette is missing")
			}
			pixels = append(pixels, c.raw...)
			pixelSize += len(c.data)
			inPixels = true
			continue
		}
		inPixels = false
		late := len(pixels) > 0

		switch c.kind {
		case "IHDR":
			return File{}, invalid("second PNG header")
		case "PLTE":
			n := len(c.data) / 3
			if late || seen["PLTE"] || seen["tRNS"] || hdr.color == pngGray || hdr.color == pngGrayAlpha ||
				len(c.data)%3 != 0 || n < 1 || n > 256 || (hdr.color == pngPalette && n > 1<<hdr.depth) {
				return File{}, invalid("bad PNG palette")
			}
			entries = n
			before = append(before, c.raw...)
		case "acTL", "fcTL", "fdAT":
			return File{}, invalid("animated PNG")
		case "eXIf":
			if !seen["eXIf"] {
				upright = orientation(c.data)
			}
		case "tRNS", "cHRM", "gAMA", "iCCP", "sRGB", "cICP", "mDCv", "cLLi":
			// Out of place after the pixel data, so viewers ignore it there.
			if late || seen[c.kind] {
				break
			}
			if c.kind == "tRNS" {
				if err := checkPNGTransparency(hdr, len(c.data), entries); err != nil {
					return File{}, err
				}
			}
			before = append(before, c.raw...)
		default:
			// An upper-case first letter marks a chunk needed to decode.
			if c.kind[0] >= 'A' && c.kind[0] <= 'Z' {
				return File{}, invalid("unknown critical PNG chunk")
			}
		}
		seen[c.kind] = true
	}
	if pixelSize == 0 {
		return File{}, invalid("PNG has no pixel data")
	}

	out := append(make([]byte, 0, len(data)), pngSignature...)
	out = append(out, first.raw...)
	if upright != 1 {
		out = appendPNGChunk(out, "eXIf", orientationTIFF(upright))
	}
	out = append(append(out, before...), pixels...)
	out = appendPNGChunk(out, "IEND", nil)
	return File{Type: PNG, Width: hdr.width, Height: hdr.height, Frames: 1, Orientation: upright, Data: out}, nil
}
