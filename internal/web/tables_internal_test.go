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
		{"problems.css", ".editor label.tag", "max-width: 100%", everyWidth},
		{"tagops.css", "form.tagop", "grid-template-columns: minmax(0, 1fr)", everyWidth},
		{"tagops.css", "form.tagop label", "grid-template-columns: minmax(0, 1fr)", everyWidth},
		{"tagops.css", "form.tagop fieldset", "grid-template-columns: minmax(0, 1fr)", everyWidth},
		{"tagops.css", "form.tagop .row label", "min-width: 0", everyWidth},
		{"tagops.css", "form.tagop label.check", "display: block", everyWidth},
		{"review.css", ".choice > span", "min-width: 0", everyWidth},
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
