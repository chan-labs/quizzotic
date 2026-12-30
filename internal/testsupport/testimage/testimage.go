// SPDX-License-Identifier: Apache-2.0

// Package testimage makes small valid image files for tests.
//
// It is test support only: production code must not import it.
package testimage

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"math/rand/v2"
)

// PNG returns an uncompressed opaque PNG of the given size whose pixels depend
// on seed, so different seeds give different files. The file is about
// 3 × w × h bytes.
func PNG(w, h int, seed uint64) []byte {
	rng := rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // test data, not secrets
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		v := rng.Uint32()
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(v), byte(v>>8), byte(v>>16), 255 //nolint:gosec // G115: the low byte is what is wanted
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// GIF returns an animated GIF with the given number of frames.
func GIF(frames int) []byte {
	pal := color.Palette{color.Black, color.White}
	g := &gif.GIF{}
	for i := range frames {
		f := image.NewPaletted(image.Rect(0, 0, 8, 8), pal)
		f.SetColorIndex(i%8, 0, 1)
		g.Image = append(g.Image, f)
		g.Delay = append(g.Delay, 10)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// LargeFrameGIF returns a two-frame GIF whose first frame is side×side noise
// (about 1.4 × side² bytes) and whose second is one pixel.
func LargeFrameGIF(side int) []byte {
	rng := rand.New(rand.NewPCG(uint64(side), 2)) //nolint:gosec // test data, not secrets
	pal := make(color.Palette, 256)
	for i := range pal {
		pal[i] = color.Gray{Y: uint8(i)}
	}
	first := image.NewPaletted(image.Rect(0, 0, side, side), pal)
	for i := range first.Pix {
		first.Pix[i] = byte(rng.Uint32()) //nolint:gosec // G115: the low byte is what is wanted
	}
	g := &gif.GIF{
		Image: []*image.Paletted{first, image.NewPaletted(image.Rect(0, 0, 1, 1), pal)},
		Delay: []int{10, 10},
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
