// SPDX-License-Identifier: Apache-2.0

package imagefile

import (
	"bytes"
	"encoding/binary"
)

const (
	exifPrefix     = "Exif\x00\x00"
	tagOrientation = 0x0112
	typeShort      = 3
)

// orientation returns the orientation (1 to 8) in the first IFD of an EXIF
// block, with or without its "Exif" prefix. EXIF is dropped either way, so a
// damaged block is not an error: it reads as 1, upright.
func orientation(exif []byte) int {
	tiff := bytes.TrimPrefix(exif, []byte(exifPrefix))
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:4]) {
	case "II*\x00":
		order = binary.LittleEndian
	case "MM\x00*":
		order = binary.BigEndian
	default:
		return 1
	}
	offset := uint64(order.Uint32(tiff[4:]))
	if offset+2 > uint64(len(tiff)) {
		return 1
	}
	ifd := tiff[offset:]
	count := int(order.Uint16(ifd))
	for i := range count {
		at := 2 + i*12
		if at+12 > len(ifd) {
			break
		}
		entry := ifd[at : at+12]
		if order.Uint16(entry) != tagOrientation {
			continue
		}
		if order.Uint16(entry[2:]) != typeShort || order.Uint32(entry[4:]) != 1 {
			return 1
		}
		if v := int(order.Uint16(entry[8:])); v >= 1 && v <= 8 {
			return v
		}
		return 1
	}
	return 1
}

// orientationTIFF returns an EXIF (TIFF) block holding only the orientation.
func orientationTIFF(o int) []byte {
	return []byte{
		'M', 'M', 0, '*', 0, 0, 0, 8, // header, first IFD at 8
		0, 1, // one entry
		tagOrientation >> 8, tagOrientation & 0xFF, 0, typeShort, 0, 0, 0, 1, 0, byte(o), 0, 0, //nolint:gosec // G115: o is 1 to 8
		0, 0, 0, 0, // no further IFD
	}
}
