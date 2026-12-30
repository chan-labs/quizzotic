// SPDX-License-Identifier: Apache-2.0

package imagefile

import (
	"bytes"
	"encoding/binary"
)

// JPEG marker codes (each follows an 0xFF byte).
const (
	markerTEM   = 0x01
	markerSOF0  = 0xC0 // baseline
	markerSOF1  = 0xC1 // extended
	markerSOF2  = 0xC2 // progressive
	markerSOF3  = 0xC3 // lossless
	markerDHT   = 0xC4
	markerSOF9  = 0xC9 // arithmetic extended
	markerSOF10 = 0xCA // arithmetic progressive
	markerSOF11 = 0xCB // arithmetic lossless
	markerDAC   = 0xCC
	markerRST0  = 0xD0
	markerRST7  = 0xD7
	markerSOI   = 0xD8
	markerEOI   = 0xD9
	markerSOS   = 0xDA
	markerDQT   = 0xDB
	markerDNL   = 0xDC
	markerDRI   = 0xDD
	markerAPP0  = 0xE0
	markerAPP1  = 0xE1
	markerAPP2  = 0xE2
	markerAPP14 = 0xEE
	markerAPP15 = 0xEF
	markerCOM   = 0xFE
)

const (
	jfifID  = "JFIF\x00"
	iccID   = "ICC_PROFILE\x00"
	adobeID = "Adobe"

	jfifHeader  = 12 // identifier, version, units, densities
	adobeHeader = 12 // identifier, version, flags, color transform
)

func appendSegment(out []byte, marker byte, payload ...[]byte) []byte {
	n := 2
	for _, p := range payload {
		n += len(p)
	}
	out = append(out, 0xFF, marker)
	out = binary.BigEndian.AppendUint16(out, uint16(n))
	for _, p := range payload {
		out = append(out, p...)
	}
	return out
}

// scanLength returns the length of the entropy-coded data at the start of data,
// which ends at the next marker that is neither a stuffed byte nor a restart.
func scanLength(data []byte) (int, bool) {
	for i := 0; ; {
		j := bytes.IndexByte(data[i:], 0xFF)
		if j < 0 || i+j+1 >= len(data) {
			return 0, false
		}
		i += j
		switch m := data[i+1]; {
		case m == 0 || (m >= markerRST0 && m <= markerRST7):
			i += 2
		case m == 0xFF: // fill byte
			i++
		default:
			return i, true
		}
	}
}

func cleanJPEG(data []byte) (File, error) {
	var (
		out      = append(make([]byte, 0, len(data)), 0xFF, markerSOI)
		f        = File{Type: JPEG, Frames: 1, Orientation: 1}
		hasFrame bool
		hasScan  bool
		hasExif  bool
	)
	for i := 2; ; {
		if i >= len(data) || data[i] != 0xFF {
			return File{}, invalid("truncated or malformed JPEG")
		}
		for i < len(data) && data[i] == 0xFF { // fill bytes
			i++
		}
		if i >= len(data) {
			return File{}, invalid("truncated JPEG")
		}
		marker := data[i]
		i++
		switch {
		case marker == markerEOI:
			if !hasScan {
				return File{}, invalid("JPEG has no image data")
			}
			out = append(out, 0xFF, markerEOI) // anything after it is dropped
			f.Data = out
			return f, nil
		case marker == markerTEM:
			continue
		case marker == 0 || marker == markerSOI || (marker >= markerRST0 && marker <= markerRST7):
			return File{}, invalid("misplaced JPEG marker")
		}

		if i+2 > len(data) {
			return File{}, invalid("truncated JPEG segment")
		}
		n := int(binary.BigEndian.Uint16(data[i:]))
		if n < 2 || n > len(data)-i {
			return File{}, invalid("truncated JPEG segment")
		}
		body := data[i+2 : i+n]
		i += n

		switch marker {
		case markerSOF0, markerSOF1, markerSOF2, markerSOF3, markerSOF9, markerSOF10, markerSOF11:
			if hasFrame || len(body) < 6 || body[5] < 1 || body[5] > 4 || len(body) != 6+3*int(body[5]) {
				return File{}, invalid("bad JPEG frame header")
			}
			f.Height = int(binary.BigEndian.Uint16(body[1:]))
			f.Width = int(binary.BigEndian.Uint16(body[3:]))
			if err := checkSides(f.Width, f.Height); err != nil {
				return File{}, err
			}
			hasFrame = true
			out = appendSegment(out, marker, body)
		case markerSOS:
			if !hasFrame || len(body) < 1 || body[0] < 1 || body[0] > 4 || len(body) != 4+2*int(body[0]) {
				return File{}, invalid("bad JPEG scan header")
			}
			size, ok := scanLength(data[i:])
			if !ok {
				return File{}, invalid("truncated JPEG image data")
			}
			out = appendSegment(out, marker, body)
			end := i + size
			for end > i && data[end-1] == 0xFF { // fill bytes before the marker
				end--
			}
			out = append(out, data[i:end]...)
			i += size
			hasScan = true
		case markerDHT, markerDQT, markerDRI, markerDNL, markerDAC:
			out = appendSegment(out, marker, body)
		case markerAPP0:
			// JFIF says how to read the colors; its thumbnail and the JFXX
			// extension (more thumbnails) are dropped.
			if len(body) >= jfifHeader && string(body[:len(jfifID)]) == jfifID {
				out = appendSegment(out, marker, body[:jfifHeader], []byte{0, 0})
			}
		case markerAPP1:
			// Only the first EXIF block, ahead of the image data, counts.
			if !hasExif && !hasScan && bytes.HasPrefix(body, []byte(exifPrefix)) {
				hasExif = true
				if f.Orientation = orientation(body); f.Orientation != 1 {
					out = appendSegment(out, marker, []byte(exifPrefix), orientationTIFF(f.Orientation))
				}
			}
		case markerAPP2:
			if bytes.HasPrefix(body, []byte(iccID)) {
				out = appendSegment(out, marker, body)
			}
		case markerAPP14: // Adobe: names the color transform
			if len(body) >= adobeHeader && string(body[:len(adobeID)]) == adobeID {
				out = appendSegment(out, marker, body[:adobeHeader])
			}
		case markerCOM:
		default:
			if marker < markerAPP0 || marker > markerAPP15 {
				return File{}, invalid("unsupported JPEG marker 0x%02X", marker)
			}
		}
	}
}
