// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bytes"
	"html/template"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
)

// md renders untrusted Markdown. Raw HTML is disabled (goldmark's default:
// html.WithUnsafe is deliberately not set), so inline and block HTML is
// replaced by a comment, and javascript:/data: link targets are dropped.
var md = goldmark.New()

// codeBlockOpen opens a code block, which scrolls in its own box, so it takes
// focus to be scrolled from the keyboard and has a name to be announced by.
// static/code-blocks.js drops the tab stop from blocks with nothing to scroll;
// without scripts every block keeps it. The role is needed for the name: a
// bare <pre> may not be labelled.
const codeBlockOpen = `<pre tabindex="0" role="group" aria-label="Code block">`

// RenderMarkdown converts untrusted Markdown to HTML that is safe to embed.
func RenderMarkdown(src string) template.HTML {
	var buf bytes.Buffer
	if err := md.Convert([]byte(src), &buf); err != nil {
		return template.HTML(template.HTMLEscapeString(src)) //nolint:gosec // G203: HTML-escaped source
	}
	// Source text is escaped, so "<pre>" is only goldmark's.
	out := strings.ReplaceAll(buf.String(), "<pre>", codeBlockOpen)
	return template.HTML(out) //nolint:gosec // G203: goldmark with raw HTML disabled and dangerous URLs filtered
}

// blankMarker matches a cloze {{id}} marker. It cannot span a tag: goldmark
// escapes '<' and '>' everywhere except in the markup it emits.
var blankMarker = regexp.MustCompile(`\{\{([^{}<>]*)\}\}`)

// replaceBlanks swaps each {{id}} marker in the text of rendered Markdown for
// repl(id), where id is the trimmed marker body; repl returns the marker
// unchanged to keep it. Markers inside a tag (an image's alt, a link's title)
// are left alone, so repl's markup only ever lands between tags. The scan is
// sound for goldmark output, which escapes '<' and '>' in text and attribute
// values, so a '<' always opens a tag or comment that the next '>' closes. The
// result is only as trusted as src and repl's output.
func replaceBlanks(src template.HTML, repl func(id, marker string) string) template.HTML {
	s := string(src)
	var b strings.Builder
	b.Grow(len(s))
	for s != "" {
		lt := strings.IndexByte(s, '<')
		if lt < 0 {
			lt = len(s)
		}
		b.WriteString(blankMarker.ReplaceAllStringFunc(s[:lt], func(m string) string {
			return repl(strings.TrimSpace(m[2:len(m)-2]), m)
		}))
		s = s[lt:]
		if s == "" {
			break
		}
		gt := strings.IndexByte(s, '>')
		if gt < 0 {
			gt = len(s) - 1
		}
		b.WriteString(s[:gt+1])
		s = s[gt+1:]
	}
	return template.HTML(b.String()) //nolint:gosec // G203: markup outside text is src's own; text gains only repl's output
}
