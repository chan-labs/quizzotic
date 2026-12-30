// SPDX-License-Identifier: Apache-2.0

package markdown

import (
	"io"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Image is how a page shows one uploaded image.
type Image struct {
	// Source is the URL of the file and Still that of an animated image's first
	// frame, empty for any other image. Both are on the instance itself.
	Source, Still string
	// Width and Height are the size the file is shown at, zero when unknown.
	Width, Height int
}

// Uploaded tells how to show the image a reference names (what follows image:,
// see Destination.Reference). ok is false when it names no image at all, which
// shows the alt text.
type Uploaded func(ref string) (img Image, ok bool)

// Render renders source as HTML into w. An image: reference becomes an <img> of
// what uploaded says. An image with any other destination becomes a link to it,
// so a page never fetches from anywhere else.
func Render(source []byte, w io.Writer, uploaded Uploaded) error {
	doc := engine.Parser().Parse(text.NewReader(source))
	// What each image needs is noted on its node first. The walk counts the
	// links it is inside, so no image has to look up through its ancestors.
	links := 0
	// The walker never fails.
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		switch t := n.(type) {
		case *ast.Link:
			if entering {
				links++
			} else {
				links--
			}
		case *ast.Image:
			if !entering {
				break
			}
			u := imageUse{inLink: links > 0}
			dest := Destination{URL: resolve(t.Destination)}
			if ref, ok := dest.Reference(); ok {
				u.reference = true
				if uploaded != nil {
					u.img, u.found = uploaded(ref)
				}
			}
			// The zero use, an external image outside a link, is not noted: an
			// attribute costs far more than such an image's few bytes.
			if u != (imageUse{}) {
				t.SetAttribute(useAttr, u)
			}
			// Images in alt text are only ever text.
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return engine.Renderer().Render(w, source, doc)
}

var useAttr = []byte("data-quizzotic-use")

type imageUse struct {
	reference, found, inLink bool
	img                      Image
}

// imageRenderer replaces goldmark's rendering of images.
type imageRenderer struct{}

// RegisterFuncs implements renderer.NodeRenderer.
func (r imageRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindImage, r.render)
}

func (imageRenderer) render(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*ast.Image)
	v, _ := n.Attribute(useAttr)
	use, _ := v.(imageUse)
	switch {
	case !use.reference:
		externalImage(w, source, n, use.inLink)
	case !use.found:
		_, _ = w.WriteString(`<span class="image-missing">`)
		writeText(w, asText(source, n))
		_, _ = w.WriteString(`</span>`)
	default:
		uploadedImage(w, source, n, use.img)
	}
	return ast.WalkSkipChildren, nil
}

func uploadedImage(w util.BufWriter, source []byte, n *ast.Image, img Image) {
	attr := func(name, value string) {
		_, _ = w.WriteString(" " + name + `="`)
		_, _ = w.Write(util.EscapeHTML([]byte(value)))
		_ = w.WriteByte('"')
	}
	// The <picture> starts an animated image still for a reader who asked for
	// reduced motion, without any script.
	if img.Still != "" {
		_, _ = w.WriteString(`<picture><source media="(prefers-reduced-motion: reduce)"`)
		attr("srcset", img.Still)
		_, _ = w.WriteString(`>`)
	}
	_, _ = w.WriteString(`<img class="qz-image"`)
	attr("src", img.Source)
	_, _ = w.WriteString(` alt="`)
	writeAlt(w, source, n)
	_ = w.WriteByte('"')
	writeTitle(w, n.Title)
	if img.Width > 0 && img.Height > 0 {
		attr("width", strconv.Itoa(img.Width))
		attr("height", strconv.Itoa(img.Height))
	}
	if img.Still != "" {
		attr("data-still", img.Still)
	}
	_, _ = w.WriteString(`>`)
	if img.Still != "" {
		_, _ = w.WriteString(`</picture>`)
	}
}

// externalImage writes a link to the image, or only its text inside a link,
// where another cannot be. Its text is the alt text, or the URL if that is
// empty.
func externalImage(w util.BufWriter, source []byte, n *ast.Image, inLink bool) {
	dest := util.URLEscape(n.Destination, true)
	// The same URLs as goldmark refuses in a link.
	link := !inLink && len(dest) > 0 && !html.IsDangerousURL(dest)
	if link {
		_, _ = w.WriteString(`<a href="`)
		_, _ = w.Write(util.EscapeHTML(dest))
		_ = w.WriteByte('"')
		writeTitle(w, n.Title)
		_ = w.WriteByte('>')
	}
	alt := asText(source, n)
	if strings.TrimSpace(alt) == "" {
		alt = string(util.EscapeHTML([]byte(resolve(n.Destination))))
	}
	writeText(w, alt)
	if link {
		_, _ = w.WriteString(`</a>`)
	}
}

func writeTitle(w util.BufWriter, title []byte) {
	if title != nil {
		_, _ = w.WriteString(` title="`)
		html.DefaultWriter.Write(w, title)
		_ = w.WriteByte('"')
	}
}

// writeText writes escaped text of an image between tags. Braces are written as
// references, so that nothing in it is taken for a cloze marker: an image holds
// no blank, wherever its text ends up.
func writeText(w util.BufWriter, escaped string) {
	_, _ = w.WriteString(strings.ReplaceAll(escaped, "{", "&#123;"))
}

// asText is what writeAlt writes, as a string. It runs once for every image
// that is not fetched, of which a text can hold very many.
func asText(source []byte, n ast.Node) string {
	var w stringWriter
	writeAlt(&w, source, n)
	return w.String()
}

// stringWriter is a util.BufWriter that writes straight into its string, so
// that no buffer is allocated for a few bytes of alt text.
type stringWriter struct{ strings.Builder }

func (*stringWriter) Available() int { return 0 }
func (*stringWriter) Buffered() int  { return 0 }
func (*stringWriter) Flush() error   { return nil }

// writeAlt writes the text under n, escaped, as goldmark writes an alt
// attribute. It is as safe in text as in an attribute.
func writeAlt(w util.BufWriter, source []byte, n ast.Node) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch t := c.(type) {
		case *ast.Text:
			v := t.Segment.Value(source)
			if t.IsRaw() {
				html.DefaultWriter.RawWrite(w, v)
			} else {
				html.DefaultWriter.Write(w, v)
			}
			if t.SoftLineBreak() || t.HardLineBreak() {
				_ = w.WriteByte('\n')
			}
		case *ast.String:
			switch {
			case t.IsCode():
				_, _ = w.Write(t.Value)
			case t.IsRaw():
				html.DefaultWriter.RawWrite(w, t.Value)
			default:
				html.DefaultWriter.Write(w, t.Value)
			}
		default:
			writeAlt(w, source, c)
		}
	}
}
