// SPDX-License-Identifier: Apache-2.0

package imagefile

import (
	"bytes"
	"encoding/binary"
)

// GIF block introducers and extension labels.
const (
	gifExtension      = 0x21
	gifImage          = 0x2C
	gifTrailer        = 0x3B
	gifPlainText      = 0x01
	gifGraphicControl = 0xF9
	gifApplication    = 0xFF

	gifHasColorTable = 0x80
	gifControlBits   = 0x1F // disposal, user input, transparency
	gifTransparent   = 0x01
)

func isGIF(data []byte) bool {
	return bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))
}

type gifFrame struct {
	control []byte // the 4-byte graphic control block, or nil
	image   []byte // descriptor, color table and pixel data, as stored
}

type gifFile struct {
	screen []byte // screen descriptor and global color table
	icc    []byte // ICC profile extension, as stored
	loop   []byte // loop count, or nil when the animation does not repeat
	frames []gifFrame
}

// subBlocks returns the length of the data sub-blocks at the start of data,
// with their terminator.
func subBlocks(data []byte) (int, error) {
	for i := 0; i < len(data); {
		n := int(data[i])
		i += 1 + n
		if n == 0 {
			return i, nil
		}
	}
	return 0, invalid("truncated GIF")
}

// colorTable returns the size in bytes of the color table announced by packed.
func colorTable(packed byte) int {
	if packed&gifHasColorTable == 0 {
		return 0
	}
	return 3 << (packed&7 + 1)
}

// readImage reads the image block at the start of data (introducer included)
// and returns it.
func (g *gifFile) readImage(data []byte) ([]byte, error) {
	if len(data) < 10 {
		return nil, invalid("truncated GIF")
	}
	left, top := int(binary.LittleEndian.Uint16(data[1:])), int(binary.LittleEndian.Uint16(data[3:]))
	w, h := int(binary.LittleEndian.Uint16(data[5:])), int(binary.LittleEndian.Uint16(data[7:]))
	cw, ch := g.canvas()
	if w == 0 || h == 0 || left+w > cw || top+h > ch {
		return nil, invalid("GIF frame is empty or outside the canvas")
	}
	table := colorTable(data[9])
	if table == 0 && colorTable(g.screen[4]) == 0 {
		return nil, invalid("GIF frame has no color table")
	}
	at := 10 + table // LZW minimum code size
	if at+1 >= len(data) || data[at] < 2 || data[at] > 8 || data[at+1] == 0 {
		return nil, invalid("truncated or malformed GIF image data")
	}
	n, err := subBlocks(data[at+1:])
	if err != nil {
		return nil, err
	}
	return data[:at+1+n], nil
}

// readExtension reads the extension at the start of data (introducer included)
// and returns its length. control is the graphic control block pending for the
// next image, which the call may set or use up.
func (g *gifFile) readExtension(data []byte, control *[]byte) (int, error) {
	if len(data) < 2 {
		return 0, invalid("truncated GIF")
	}
	n, err := subBlocks(data[2:])
	if err != nil {
		return 0, err
	}
	body := data[2 : 2+n]
	switch data[1] {
	case gifGraphicControl:
		if len(body) != 6 || body[0] != 4 {
			return 0, invalid("bad GIF graphic control block")
		}
		*control = body[1:5]
	case gifPlainText: // dropped, along with the control block meant for it
		*control = nil
	case gifApplication:
		if len(body) < 13 || body[0] != 11 {
			break
		}
		switch string(body[1:12]) {
		case "NETSCAPE2.0", "ANIMEXTS1.0":
			if g.loop == nil && len(body) >= 17 && body[12] == 3 && body[13] == 1 {
				g.loop = body[14:16]
			}
		case "ICCRGBG1012":
			if g.icc == nil {
				g.icc = data[:2+n]
			}
		}
	}
	return 2 + n, nil
}

func (g *gifFile) canvas() (int, int) {
	return int(binary.LittleEndian.Uint16(g.screen)), int(binary.LittleEndian.Uint16(g.screen[2:]))
}

// parseGIF reads every block up to the trailer, enforcing the limits. Comments,
// plain text, other application data and anything after the trailer are not
// recorded, so encoding drops them.
func parseGIF(data []byte) (*gifFile, error) {
	if len(data) < 13 {
		return nil, invalid("truncated GIF")
	}
	start := 13 + colorTable(data[10])
	if start > len(data) {
		return nil, invalid("truncated GIF")
	}
	g := &gifFile{screen: data[6:start]}
	w, h := g.canvas()
	if err := checkSides(w, h); err != nil {
		return nil, err
	}

	var control []byte
	for i := start; i < len(data); {
		switch data[i] {
		case gifTrailer:
			if len(g.frames) == 0 {
				return nil, invalid("GIF has no frames")
			}
			return g, nil
		case gifExtension:
			n, err := g.readExtension(data[i:], &control)
			if err != nil {
				return nil, err
			}
			i += n
		case gifImage:
			if len(g.frames) == MaxFrames {
				return nil, invalid("GIF has over %d frames", MaxFrames)
			}
			// Every frame is shown at the size of the canvas.
			if int64(w)*int64(h)*int64(len(g.frames)+1) > MaxGIFPixels {
				return nil, invalid("GIF has over %d pixels across its frames", MaxGIFPixels)
			}
			image, err := g.readImage(data[i:])
			if err != nil {
				return nil, err
			}
			g.frames = append(g.frames, gifFrame{control: control, image: image})
			control = nil
			i += len(image)
		default:
			return nil, invalid("unknown GIF block")
		}
	}
	return nil, invalid("truncated GIF")
}

func appendControl(out []byte, packed, delayLo, delayHi, transparent byte) []byte {
	return append(out, gifExtension, gifGraphicControl, 4, packed, delayLo, delayHi, transparent, 0)
}

func (g *gifFile) appendHeader(out []byte) []byte {
	out = append(append(out, "GIF89a"...), g.screen...)
	return append(out, g.icc...)
}

func cleanGIF(data []byte) (File, error) {
	g, err := parseGIF(data)
	if err != nil {
		return File{}, err
	}
	out := g.appendHeader(make([]byte, 0, len(data)))
	if g.loop != nil {
		out = append(out, gifExtension, gifApplication, 11)
		out = append(out, "NETSCAPE2.0"...)
		out = append(out, 3, 1, g.loop[0], g.loop[1], 0)
	}
	for _, f := range g.frames {
		if c := f.control; c != nil {
			out = appendControl(out, c[0]&gifControlBits, c[1], c[2], c[3])
		}
		out = append(out, f.image...)
	}
	out = append(out, gifTrailer)
	w, h := g.canvas()
	return File{Type: GIF, Width: w, Height: h, Frames: len(g.frames), Orientation: 1, Data: out}, nil
}

// FirstFrame returns a still GIF holding the first frame of the GIF in data,
// with the same canvas, color profile and transparency. It is meant for a file
// Clean returned. It returns ErrUnsupportedType when data is not a GIF, and
// ErrInvalid when the GIF does not pass Clean's checks.
func FirstFrame(data []byte) ([]byte, error) {
	if !isGIF(data) {
		return nil, ErrUnsupportedType
	}
	g, err := parseGIF(data)
	if err != nil {
		return nil, err
	}
	first := g.frames[0]
	// Sized to the still, not to data: a caller may hold it for a while. The 6
	// is the signature, the 8 a control block and the 1 the trailer.
	out := g.appendHeader(make([]byte, 0, 6+len(g.screen)+len(g.icc)+8+len(first.image)+1))
	// Delay and disposal mean nothing without a second frame.
	if c := first.control; c != nil && c[0]&gifTransparent != 0 {
		out = appendControl(out, gifTransparent, 0, 0, c[3])
	}
	out = append(out, first.image...)
	return append(out, gifTrailer), nil
}
