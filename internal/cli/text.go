// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// terminalSafe replaces control characters other than newline and tab, so
// that text written by users and agents cannot drive the terminal.
func terminalSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

// held keeps finished text away from the Markdown rewriting that follows. Its
// markers use NUL, which terminalSafe has removed from the input.
type held []string

var reHeld = regexp.MustCompile("\x00([0-9]+)\x00")

func (h *held) hold(s string) string {
	*h = append(*h, s)
	return "\x00" + strconv.Itoa(len(*h)-1) + "\x00"
}

func (h held) restore(s string) string {
	return reHeld.ReplaceAllStringFunc(s, func(m string) string {
		i, _ := strconv.Atoi(m[1 : len(m)-1])
		return h[i]
	})
}

// holdImages replaces each Markdown image with its alt text and URL, found
// with the parser the web pages render with. base is the instance's address;
// an image uploaded to it (image:<id>) gets the URL of its file. Image syntax
// inside code is left as it is.
func holdImages(md, base string, h *held) string {
	if !strings.Contains(md, "![") {
		return md
	}
	src := []byte(md)
	ctx := parser.NewContext()
	doc := goldmark.DefaultParser().Parse(text.NewReader(src), parser.WithContext(ctx))
	var code []text.Segment
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.CodeBlock, *ast.FencedCodeBlock:
			lines := n.Lines()
			for i := range lines.Len() {
				code = append(code, lines.At(i))
			}
		case *ast.CodeSpan:
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					code = append(code, t.Segment)
				}
			}
		}
		return ast.WalkContinue, nil
	})
	// The walk is in document order, so the segments are sorted.
	inCode := func(i int) bool {
		n := sort.Search(len(code), func(n int) bool { return code[n].Stop > i })
		return n < len(code) && code[n].Start <= i
	}
	closing := closingBrackets(md)

	var b strings.Builder
	for i := 0; i < len(md); {
		switch {
		case strings.HasPrefix(md[i:], "![") && inCode(i):
			b.WriteString(h.hold("!["))
			i += 2
			continue
		case md[i] == '\\' && i+1 < len(md) && !inCode(i):
			b.WriteString(md[i : i+2])
			i += 2
			continue
		case strings.HasPrefix(md[i:], "!["):
			if alt, dest, end, ok := parseImage(md, i, closing, ctx); ok {
				b.WriteString(h.hold(imageText(alt, dest, base)))
				i = end
				continue
			}
		}
		b.WriteByte(md[i])
		i++
	}
	return b.String()
}

// imageText is how an image reads in the terminal.
func imageText(alt, dest, base string) string {
	// Markup only: images nested in alt text are not read again.
	alt = strings.Join(strings.Fields(stripMarkup(alt)), " ")
	alt = string(util.UnescapePunctuations([]byte(alt)))
	if id, ok := strings.CutPrefix(dest, "image:"); ok {
		if u, err := url.Parse(base); err == nil {
			u.User = nil // a password in --server is not for the screen
			base = u.String()
		}
		return "[image: " + alt + "] " + terminalSafe(base) + "/api/v1/images/" + url.PathEscape(id) + "/content"
	}
	// Any other destination is a link, as on the web.
	if alt == "" {
		return dest
	}
	return alt + " (" + dest + ")"
}

// The most bytes read for a link destination with its title, and for a
// reference label (999 characters in CommonMark). They keep the work linear in
// the length of the text, whatever it holds.
const (
	maxDestination = 4 << 10
	maxLabel       = 4 * 999
)

// parseImage reads the image starting at md[start:], which begins "![": inline
// or by reference. closing is closingBrackets(md). end is the index after it.
func parseImage(md string, start int, closing map[int]int, ctx parser.Context) (alt, dest string, end int, ok bool) {
	stop, found := closing[start+1]
	if !found {
		return "", "", 0, false
	}
	alt, end = md[start+2:stop], stop+1
	if end < len(md) && md[end] == '(' {
		if dest, n, ok := parseDestination(md[end+1 : min(len(md), end+1+maxDestination)]); ok {
			return alt, dest, end + 1 + n, true
		}
	}
	label := alt
	if c, found := closing[end]; found {
		if c > end+1 {
			label = md[end+1 : c]
		}
		end = c + 1
	}
	if len(label) > maxLabel {
		return "", "", 0, false
	}
	ref, found := ctx.Reference(util.ToLinkReference([]byte(label)))
	if !found {
		return "", "", 0, false
	}
	return alt, string(util.UnescapePunctuations(ref.Destination())), end, true
}

// closingBrackets maps the index of each '[' in md to that of the ']' closing
// it, skipping escaped ones.
func closingBrackets(md string) map[int]int {
	out := map[int]int{}
	var open []int
	for i := 0; i < len(md); i++ {
		switch md[i] {
		case '\\':
			i++
		case '[':
			open = append(open, i)
		case ']':
			if n := len(open); n > 0 {
				out[open[n-1]], open = i, open[:n-1]
			}
		}
	}
	return out
}

// parseDestination reads "dest)" or `<dest> "title")` from the start of md.
// end is the index after the ')'.
func parseDestination(md string) (dest string, end int, ok bool) {
	i := 0
	skipSpace := func() {
		for i < len(md) && (md[i] == ' ' || md[i] == '\t' || md[i] == '\n') {
			i++
		}
	}
	skipSpace()
	from := i
	if i < len(md) && md[i] == '<' {
		n := strings.IndexByte(md[i:], '>')
		if n < 0 {
			return "", 0, false
		}
		dest, i = md[i+1:i+n], i+n+1
	} else {
		depth := 0
	scan:
		for ; i < len(md); i++ {
			switch md[i] {
			case '\\':
				i++
			case '(':
				depth++
			case ')':
				if depth == 0 {
					break scan
				}
				depth--
			case ' ', '\t', '\n':
				break scan
			}
		}
		i = min(i, len(md))
		dest = md[from:i]
	}
	skipSpace()
	if i < len(md) && (md[i] == '"' || md[i] == '\'' || md[i] == '(') {
		quote := md[i]
		if quote == '(' {
			quote = ')'
		}
		for i++; i < len(md) && md[i] != quote; i++ {
			if md[i] == '\\' {
				i++
			}
		}
		i++
		skipSpace()
	}
	if i >= len(md) || md[i] != ')' {
		return "", 0, false
	}
	return string(util.UnescapePunctuations([]byte(dest))), i + 1, true
}
