// SPDX-License-Identifier: Apache-2.0

package web

import (
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The served brand files are copies of docs/branding/option-d, the source.
// The favicon is the light drawing plus the dark one's colours in a media
// query, so both docs files are checked against it.
func TestBrandAssetsMatchDocs(t *testing.T) {
	docs := func(name string) string {
		t.Helper()
		b, err := os.ReadFile("../../docs/branding/option-d/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	served := func(name string) string {
		t.Helper()
		b, err := fs.ReadFile(staticFS, "static/brand/"+name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, name := range []string{"logomark.svg", "logomark-dark.svg"} {
		if served(name) != docs(name) {
			t.Errorf("static/brand/%s differs from docs/branding/option-d", name)
		}
	}

	icon, light, dark := served("favicon.svg"), docs("favicon.svg"), docs("favicon-dark.svg")
	added := regexp.MustCompile(`(?s)  <!--.*?-->\n  <style>.*?</style>\n`)
	if added.ReplaceAllString(icon, "") != light {
		t.Error("favicon.svg without its comment and style differs from docs favicon.svg")
	}
	colour := regexp.MustCompile(`(stroke|fill)="(#[0-9a-f]{6})"`)
	from, to := colour.FindAllStringSubmatch(light, -1), colour.FindAllStringSubmatch(dark, -1)
	if len(from) == 0 || len(from) != len(to) {
		t.Fatalf("light favicon has %d colours, dark %d", len(from), len(to))
	}
	_, media, ok := strings.Cut(icon, "@media (prefers-color-scheme: dark)")
	if !ok {
		t.Fatal("favicon.svg has no dark media query")
	}
	media, _, _ = strings.Cut(media, "</style>")
	var want []string
	for i := range from {
		want = append(want, `[`+from[i][1]+`="`+from[i][2]+`"] { `+to[i][1]+`: `+to[i][2]+`; }`)
	}
	for _, rule := range want {
		if !strings.Contains(media, rule) {
			t.Errorf("favicon.svg dark rules lack %s", rule)
		}
	}
	slices.Sort(want)
	if n := strings.Count(media, "{ "); n != len(slices.Compact(want)) {
		t.Errorf("favicon.svg has %d dark rules, want %d", n, len(slices.Compact(want)))
	}
}
