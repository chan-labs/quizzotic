// SPDX-License-Identifier: Apache-2.0

// Package markdown is the one Markdown parser of Quizzotic: the pages render
// with it and the image references of a problem are found with it, so what is
// a reference is exactly what the page would show as an image (a code block,
// for one, holds none).
package markdown

import (
	"io"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// engine handles untrusted Markdown. Raw HTML is disabled (goldmark's default:
// html.WithUnsafe is deliberately not set), so inline and block HTML is
// replaced by a comment, and javascript:/data: link targets are dropped.
var engine = goldmark.New()

// Convert renders source as HTML into w.
func Convert(source []byte, w io.Writer) error { return engine.Convert(source, w) }

// ImageScheme starts the destination of an uploaded image: image:<image id>.
// It is matched without regard to case, as URL schemes are.
const ImageScheme = "image:"

// Image is one image of a Markdown document, inline or reference style. An
// image written inside another's alt text is listed too.
type Image struct {
	// Alt is the alt text as the page shows it.
	Alt string
	// AltSource is everything written as alt text, escapes and entities
	// unresolved, including the raw HTML the page leaves out.
	AltSource string
	// Destination is the URL with escapes and entities resolved, as the
	// renderer resolves them.
	Destination string
	// RawDestination is the URL as the source spells it, so a caller can
	// replace it in the source.
	RawDestination string
}

// Reference returns what follows image: in the destination, and whether the
// image is a reference to an uploaded one at all. The reference is not checked:
// it may be empty or no ID.
func (i Image) Reference() (string, bool) {
	if len(i.Destination) < len(ImageScheme) || !strings.EqualFold(i.Destination[:len(ImageScheme)], ImageScheme) {
		return "", false
	}
	return i.Destination[len(ImageScheme):], true
}

// Images lists the images of source in document order.
func Images(source string) []Image {
	// Every image starts with "![", and parsing costs far more than looking.
	if !strings.Contains(source, "![") {
		return nil
	}
	src := []byte(source)
	var out []Image
	// The walker never fails.
	_ = ast.Walk(engine.Parser().Parse(text.NewReader(src)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		img, ok := n.(*ast.Image)
		if !ok || !entering {
			return ast.WalkContinue, nil
		}
		var alt, raw strings.Builder
		altText(img, src, &alt, &raw)
		out = append(out, Image{Alt: alt.String(), AltSource: raw.String(),
			Destination: resolve(img.Destination), RawDestination: string(img.Destination)})
		return ast.WalkContinue, nil
	})
	return out
}

func resolve(b []byte) string {
	return string(util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(b))))
}

// altText collects the text under n the way goldmark's HTML renderer builds an
// alt attribute: the text of every descendant, and nothing for raw HTML and
// autolinks.
func altText(n ast.Node, src []byte, alt, raw *strings.Builder) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ast.Text:
			v := t.Segment.Value(src)
			raw.Write(v)
			if t.IsRaw() {
				alt.Write(v)
			} else {
				alt.WriteString(resolve(v))
			}
			if t.SoftLineBreak() || t.HardLineBreak() {
				alt.WriteByte('\n')
				raw.WriteByte('\n')
			}
		case *ast.String:
			alt.Write(t.Value)
			raw.Write(t.Value)
		case *ast.RawHTML:
			for i := range t.Segments.Len() {
				s := t.Segments.At(i)
				raw.Write(s.Value(src))
			}
		case *ast.AutoLink:
			raw.Write(t.Label(src))
		default:
			altText(c, src, alt, raw)
		}
	}
}
