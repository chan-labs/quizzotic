// SPDX-License-Identifier: Apache-2.0

package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// A pending operation's preview sentence sits outside the table's scroll box,
// where it can't be cut off, and still names the table.
func TestPreviewCaptionOutsideScrollBox(t *testing.T) {
	b, err := fs.ReadFile(templateFS, "templates/tag_ops.html")
	if err != nil {
		t.Fatal(err)
	}
	want := regexp.MustCompile(`<p class="preview-caption" id="op-\{\{\.ID\}\}-preview">Preview:[^\n]*</p>\s*` +
		`<div class="table-scroll"[^>]*>\s*<table class="tags" aria-labelledby="op-\{\{\.ID\}\}-preview">`)
	if !want.Match(b) {
		t.Error("tag_ops.html: preview caption is not before the scroll box and labelling its table")
	}
}

// A wide table must scroll in its own box, not scroll the whole page on a
// narrow screen. So every table sits in a .table-scroll div that is a named
// region and can be focused, to be scrolled from the keyboard.
func TestTablesScrollInsideTheirOwnRegion(t *testing.T) {
	tag := regexp.MustCompile(`<div\b[^>]*>|</div>|<table\b`)
	wrapper := regexp.MustCompile(`^<div class="table-scroll" role="region" aria-label="[^"]+" tabindex="0">$`)
	names, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	tables := 0
	for _, name := range names {
		b, err := fs.ReadFile(templateFS, name)
		if err != nil {
			t.Fatal(err)
		}
		var divs []bool // true for each open div that is a wrapper
		wrapped := 0    // open wrappers
		for _, loc := range tag.FindAllIndex(b, -1) {
			switch s := string(b[loc[0]:loc[1]]); {
			case s == "<table":
				tables++
				if wrapped == 0 {
					t.Errorf("%s:%d: table outside a .table-scroll region", name, strings.Count(string(b[:loc[0]]), "\n")+1)
				}
			case s == "</div>":
				if len(divs) == 0 {
					t.Fatalf("%s: unbalanced </div>", name)
				}
				if divs[len(divs)-1] {
					wrapped--
				}
				divs = divs[:len(divs)-1]
			default:
				w := wrapper.MatchString(s)
				if w {
					wrapped++
				}
				divs = append(divs, w)
			}
		}
	}
	if tables == 0 {
		t.Fatal("found no tables; is the pattern stale?")
	}
}

// Content other than tables has to shrink or wrap to fit the page. Go tests
// can't lay a page out, so this pins the rules that do it. Rules marked narrow
// must sit in a media block, so wider screens don't split words to fit; the
// rest must apply at every width.
func TestContainmentRules(t *testing.T) {
	const everyWidth, narrowOnly = false, true
	// Checkbox and radio labels, and the box inside one.
	const (
		labelled = `main label:not(.choice):has(> input[type="checkbox"], > input[type="radio"])`
		box      = `main label:not(.choice) > :is(input[type="checkbox"], input[type="radio"])`
	)
	for _, tc := range []struct {
		file, selector, decl string
		narrow               bool
	}{
		// position: relative keeps absolutely positioned .sr-only text inside
		// the box; without it such text still widens the page.
		{"app.css", ".table-scroll", "position: relative", everyWidth},
		{"app.css", ".table-scroll", "overflow-x: auto", everyWidth},
		// Long unbroken words (names, URLs) wrap. Only narrow screens may
		// also break words to shrink a box, and never in tables.
		{"app.css", "main", "overflow-wrap: break-word", everyWidth},
		{"app.css", "main", "overflow-wrap: anywhere", narrowOnly},
		{"app.css", "table, button", "overflow-wrap: normal", narrowOnly},
		{"app.css", "main pre", "overflow-x: auto", everyWidth},
		{"app.css", "main pre", "white-space: pre-wrap", narrowOnly},
		{"app.css", "main img", "max-width: 100%", everyWidth},
		{"app.css", "fieldset", "min-width: 0", everyWidth},
		{"app.css", ":where(select)", "max-width: 100%", everyWidth},
		{"problems.css", ".filters label", "min-width: 0", everyWidth},
		{"problems.css", ".filters label", "max-width: 100%", everyWidth},
		{"problems.css", ".editor .blank-row label", "min-width: 0", everyWidth},
		{"problems.css", ".editor label.tag", "max-width: calc(100% - 1rem)", everyWidth},
		{"problems.css", ".editor label.tag", "margin-right: 1rem", everyWidth},
		{"tagops.css", "form.tagop", "grid-template-columns: minmax(0, 1fr)", everyWidth},
		{"tagops.css", "form.tagop label", "grid-template-columns: minmax(0, 1fr)", everyWidth},
		{"tagops.css", "form.tagop fieldset", "grid-template-columns: minmax(0, 1fr)", everyWidth},
		{"tagops.css", "form.tagop .row label", "min-width: 0", everyWidth},
		{"tagops.css", "form.tagop label.check", "display: block", everyWidth},
		{"review.css", ".choice > span", "min-width: 0", everyWidth},
		// A cloze blank's input never grows wider than its line, and the
		// editor's accepted-answers box takes a row of its own.
		{"review.css", ".blank-input", "max-width: 100%", everyWidth},
		{"problems.css", ".editor .blank-row", "flex-wrap: wrap", everyWidth},
		{"problems.css", ".editor .blank-row textarea", "flex: 1 1 100%", everyWidth},
		// Hanging indent: the label pads its text and the box sits in the
		// padding, out of the text flow, so every line starts at the same
		// place and a long unbroken name starts beside the box.
		{"app.css", labelled, "position: relative", everyWidth},
		{"app.css", labelled, "padding-left: 1.5rem", everyWidth},
		{"app.css", box, "position: absolute", everyWidth},
		{"app.css", box, "left: 0", everyWidth},
		{"app.css", box, "width: 1rem", everyWidth},
		{"app.css", box, "margin: 0", everyWidth},
		{"app.css", ":where(" + labelled + ")", "display: inline-block", everyWidth},
	} {
		css, err := fs.ReadFile(staticFS, "static/"+tc.file)
		if err != nil {
			t.Fatal(err)
		}
		// Rules inside a media block are indented; top-level rules are not.
		indent := ""
		if tc.narrow {
			indent = `[ \t]+`
		}
		rule := regexp.MustCompile(`(?m)^` + indent + regexp.QuoteMeta(tc.selector) + ` \{([^}]*)\}`)
		found := false
		for _, m := range rule.FindAllSubmatch(css, -1) {
			found = found || strings.Contains(string(m[1]), tc.decl)
		}
		everywhere := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(tc.selector) + ` \{[^}]*` + regexp.QuoteMeta(tc.decl))
		if tc.narrow && everywhere.Match(css) {
			t.Errorf("%s: %q applies %q at every width", tc.file, tc.selector, tc.decl)
		}
		if !found {
			t.Errorf("%s: no %q rule with %q", tc.file, tc.selector, tc.decl)
		}
	}
}
