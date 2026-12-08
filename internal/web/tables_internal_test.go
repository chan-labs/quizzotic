// SPDX-License-Identifier: Apache-2.0

package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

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

	css, err := fs.ReadFile(staticFS, "static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	// position: relative keeps absolutely positioned .sr-only text inside the
	// box; without it such text still widens the page.
	rule := regexp.MustCompile(`(?m)^\.table-scroll \{([^}]*)\}`).FindSubmatch(css)
	for _, decl := range []string{"overflow-x: auto", "position: relative"} {
		if rule == nil || !strings.Contains(string(rule[1]), decl) {
			t.Errorf("app.css .table-scroll rule lacks %q", decl)
		}
	}
}
