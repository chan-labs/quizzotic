// SPDX-License-Identifier: Apache-2.0

package web

import (
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssColour  = regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b|\b(rgba?|hsla?|hwb|lab|lch|oklab|oklch)\(|:[^;{}]*\b(white|black|red|green|blue|gr[ae]y|orange)\b`)
	// border-radius and its per-corner longhands, with the declared value.
	cssRadius = regexp.MustCompile(`(?i)\bborder(?:-[a-z]+-[a-z]+)?-radius\s*:\s*([^;}]*)`)
	// A radius value is made of radius tokens, 0 and inherit only.
	cssRadiusValue = regexp.MustCompile(`^(?:(?:var\(--ds-radius-[a-z]+\)|0|inherit|/)(?:\s+|$))+(?:!important)?$`)
	// The documented error-on-raised override, in app.css's dark block only.
	cssOverride = regexp.MustCompile(`(@media \(prefers-color-scheme: dark\) \{\s*:root \{[^}]*)--error-on-raised: #ea6e80;`)
)

// cssLiterals returns the colours and radii that css hard-codes. name is the
// file's path in staticFS.
func cssLiterals(name, css string) []string {
	css = cssComment.ReplaceAllString(css, "")
	if name == "static/app.css" {
		css = cssOverride.ReplaceAllString(css, "$1")
	}
	got := cssColour.FindAllString(css, -1)
	for _, m := range cssRadius.FindAllStringSubmatch(css, -1) {
		if !cssRadiusValue.MatchString(strings.TrimSpace(m[1])) {
			got = append(got, strings.TrimSpace(m[0]))
		}
	}
	return got
}

// Colours and radii live in tokens.css. The one exception is the documented
// error-on-raised override in app.css.
func TestStaticCSSColoursAndRadiiComeFromTokens(t *testing.T) {
	var files []string
	err := fs.WalkDir(staticFS, "static", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && path.Ext(name) == ".css" && name != "static/tokens.css" {
			files = append(files, name)
		}
		return err
	})
	if err != nil || !slices.Contains(files, "static/app.css") {
		t.Fatalf("stylesheets = %q: %v", files, err)
	}
	for _, name := range files {
		body, err := fs.ReadFile(staticFS, name)
		if err != nil {
			t.Fatal(err)
		}
		if got := cssLiterals(name, string(body)); got != nil {
			t.Errorf("%s hard-codes %q; use a token", name, got)
		}
	}
}

// The check itself: what it must catch and what it must let through.
func TestCSSLiteralDetection(t *testing.T) {
	const dark = "@media (prefers-color-scheme: dark) { :root { --error-on-raised: #ea6e80; } }"
	for _, c := range []struct {
		file, css string
		bad       bool
	}{
		{"static/a.css", "a { color: #fff }", true},
		{"static/a.css", "a { color: #14213A80; }", true},
		{"static/a.css", "a { color: RGB(0 0 0) }", true},
		{"static/a.css", "a { background: rgba(0,0,0,.5) }", true},
		{"static/a.css", "a { border: 1px solid hsl(0 0% 0%) }", true},
		{"static/a.css", "a { --x: hsla(0,0%,0%,1) }", true},
		{"static/a.css", "a { color: white }", true},
		{"static/a.css", "a { border-radius: 4px }", true},
		{"static/a.css", "a { border-radius:50%; }", true},
		{"static/a.css", "a { border-top-left-radius: 0.5rem }", true},
		{"static/a.css", "a { border-start-end-radius: 2px }", true},
		{"static/a.css", "a { -webkit-border-radius: 2px }", true},
		{"static/a.css", "a { border-radius: var(--ds-radius-board) 3px }", true},
		{"static/a.css", "a { border-radius: var(--ds-radius-board, 3px) }", true},
		{"static/a.css", "a { border-radius: var(--my-radius) }", true},
		{"static/a.css", dark, true},
		{"static/app.css", ":root { --error-on-raised: #ea6e80; }", true},
		{"static/app.css", dark + " a { color: #ea6e80 }", true},
		{"static/app.css", dark, false},
		{"static/a.css", "/* #fff, 4px */ a { color: var(--ink) }", false},
		{"static/a.css", "a { border-radius: 0 }", false},
		{"static/a.css", "a { border-radius: var(--ds-radius-board) var(--ds-radius-board) 0 0; }", false},
		{"static/a.css", "a { border-radius: var(--ds-radius-pill) !important }", false},
	} {
		if got := cssLiterals(c.file, c.css); (got != nil) != c.bad {
			t.Errorf("%s %q: found %q, want a finding: %v", c.file, c.css, got, c.bad)
		}
	}
}
