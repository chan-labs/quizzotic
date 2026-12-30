// SPDX-License-Identifier: Apache-2.0

// Package markdown is the one Markdown parser of Quizzotic: the pages render
// with it and the image references of a problem are found with it, so what is
// a reference is exactly what the page would show as an image (a code block,
// for one, holds none).
package markdown

import (
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// engine handles untrusted Markdown. Raw HTML is disabled (goldmark's default:
// html.WithUnsafe is deliberately not set), so inline and block HTML is
// replaced by a comment, and javascript:/data: link targets are dropped.
var engine = goldmark.New(goldmark.WithRendererOptions(
	// Below the default HTML renderer's 1000, so it renders images instead.
	renderer.WithNodeRenderers(util.Prioritized(imageRenderer{}, 100))))

// ImageScheme starts the destination of an uploaded image: image:<image id>.
// It is matched without regard to case, as URL schemes are.
const ImageScheme = "image:"

// Document is what the images of a Markdown text say. Everything in it is at
// most about the size of the text, however the images are nested or however
// often a reference definition is used.
type Document struct {
	// Destinations are the image URLs, one for each place the source spells
	// one: an inline image, or a reference definition that images use. They are
	// in the order of their first use. Images written inside another's alt text
	// count too.
	Destinations []Destination
	// Alts are the alt texts of the images that are not inside another's. A
	// nested image's alt text is part of the outer one's.
	Alts []Alt
}

// Destination is one image URL of a document.
type Destination struct {
	// URL has escapes and entities resolved, as the renderer resolves them.
	URL string
	// Raw is the URL as the source spells it, so a caller can replace it in
	// the source (all of them in one pass, as with a strings.Replacer).
	Raw string
	// Offset is where Raw starts in the source, so that a caller can replace
	// exactly that spelling and nothing that merely reads like it, or -1 when
	// the parser copied the bytes and their place is not known.
	Offset int
	// BlankAlt says that an image with this destination shows no alt text.
	BlankAlt bool
}

// Alt is the alt text of one image.
type Alt struct {
	// Text is the alt text as the page shows it.
	Text string
	// Source is everything written as alt text, escapes and entities
	// unresolved, including the raw HTML the page leaves out.
	Source string
}

// Reference returns what follows image: in the URL, and whether the image is a
// reference to an uploaded one at all. The reference is not checked: it may be
// empty or no ID.
func (d Destination) Reference() (string, bool) {
	if len(d.URL) < len(ImageScheme) || !strings.EqualFold(d.URL[:len(ImageScheme)], ImageScheme) {
		return "", false
	}
	return d.URL[len(ImageScheme):], true
}

// Parse reads the images of source, in time and memory that do not grow with
// how deeply they nest.
func Parse(source string) Document {
	var doc Document
	// Every image starts with "![", and parsing costs far more than looking.
	if !strings.Contains(source, "![") {
		return doc
	}
	src := []byte(source)
	// Images that use one reference definition share its bytes, so they are
	// told apart from other destinations by where the bytes are.
	type spelling struct {
		first *byte
		n     int
	}
	seen := map[spelling]int{}
	// open has one entry for each image the walk is inside: whether it has
	// shown any text yet.
	var open []bool
	show := func(text []byte, raw bool) {
		if len(open) == 0 || open[len(open)-1] {
			return
		}
		s := string(text)
		if !raw {
			s = resolve(text)
		}
		open[len(open)-1] = strings.TrimSpace(s) != ""
	}
	// The walker never fails.
	_ = ast.Walk(engine.Parser().Parse(text.NewReader(src)), func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch t := n.(type) {
		case *ast.Text:
			if entering {
				show(t.Segment.Value(src), t.IsRaw())
			}
		case *ast.String:
			if entering {
				show(t.Value, true)
			}
		case *ast.Image:
			if entering {
				if len(open) == 0 {
					var alt, raw strings.Builder
					altText(t, src, &alt, &raw)
					doc.Alts = append(doc.Alts, Alt{Text: alt.String(), Source: raw.String()})
				}
				open = append(open, false)
				break
			}
			shown := open[len(open)-1]
			open = open[:len(open)-1]
			if shown && len(open) > 0 {
				open[len(open)-1] = true
			}
			key := spelling{n: len(t.Destination)}
			if key.n > 0 {
				key.first = &t.Destination[0]
			}
			i, ok := seen[key]
			if !ok {
				i = len(doc.Destinations)
				seen[key] = i
				doc.Destinations = append(doc.Destinations,
					Destination{URL: resolve(t.Destination), Raw: string(t.Destination), Offset: offsetIn(src, t.Destination)})
			}
			doc.Destinations[i].BlankAlt = doc.Destinations[i].BlankAlt || !shown
		}
		return ast.WalkContinue, nil
	})
	return doc
}

// offsetIn returns where part starts in src, when part is a slice of src, else
// -1. A slice of src reaches to the end of src's array, so its capacity says
// where it starts.
func offsetIn(src, part []byte) int {
	i := cap(src) - cap(part)
	if len(part) == 0 || i < 0 || i+len(part) > len(src) || &src[i] != &part[0] {
		return -1
	}
	return i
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
