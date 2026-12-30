// SPDX-License-Identifier: Apache-2.0

package markdown_test

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/markdown"
)

func TestImages(t *testing.T) {
	type got struct{ alt, ref string }
	for name, c := range map[string]struct {
		src  string
		want []got
	}{
		"inline":             {"a ![A curve](image:abc) b", []got{{"A curve", "abc"}}},
		"reference style":    {"![A curve][c]\n\n[c]: image:abc", []got{{"A curve", "abc"}}},
		"shortcut":           {"![c]\n\n[c]: image:abc", []got{{"c", "abc"}}},
		"angle brackets":     {"![x](<image:abc>)", []got{{"x", "abc"}}},
		"with a title":       {`![x](image:abc "t")`, []got{{"x", "abc"}}},
		"upper case scheme":  {"![x](IMAGE:abc)", []got{{"x", "abc"}}},
		"entity in scheme":   {"![x](image&#58;abc)", []got{{"x", "abc"}}},
		"escape in scheme":   {`![x](image\:abc)`, []got{{"x", "abc"}}},
		"formatted alt":      {"![*a* `b` c_d_e](image:abc)", []got{{"a b c_d_e", "abc"}}},
		"entity alt":         {"![a&amp;b&nbsp;](image:abc)", []got{{"a&b\u00a0", "abc"}}},
		"raw html alt":       {"![<br>](image:abc)", []got{{"", "abc"}}},
		"in a link":          {"[![x](image:abc)](https://example.com)", []got{{"x", "abc"}}},
		"nested":             {"![o ![i](image:def)](image:abc)", []got{{"o i", "def"}, {"", "abc"}}},
		"two":                {"![a](image:1) ![b](image:2)", []got{{"a", "1"}, {"b", "2"}}},
		"fenced code":        {"```\n![x](image:abc)\n```", nil},
		"tilde code":         {"~~~\n![x](image:abc)\n~~~", nil},
		"indented code":      {"    ![x](image:abc)", nil},
		"code span":          {"`![x](image:abc)`", nil},
		"escaped":            {`\![x](image:abc)`, nil},
		"html block":         {"<div>\n![x](image:abc)\n</div>", nil},
		"a link":             {"[x](image:abc)", nil},
		"external":           {"![x](https://example.com/a.png)", nil},
		"no image at all":    {"image:abc", nil},
		"undefined shortcut": {"![c]", nil},
	} {
		doc := markdown.Parse(c.src)
		var refs []got
		for i, d := range doc.Destinations {
			if ref, ok := d.Reference(); ok {
				g := got{ref: ref}
				if i < len(doc.Alts) {
					g.alt = doc.Alts[i].Text
				}
				if d.BlankAlt != (strings.TrimSpace(g.alt) == "") && name != "nested" {
					t.Errorf("%s: blank = %v with alt %q", name, d.BlankAlt, g.alt)
				}
				refs = append(refs, g)
			}
		}
		if !reflect.DeepEqual(refs, c.want) {
			t.Errorf("%s: %q = %+v, want %+v", name, c.src, refs, c.want)
		}
		// What is found is what the page shows: the same number of <img> tags,
		// but for an image flattened into another's alt text.
		var page bytes.Buffer
		anyRef := func(ref string) (markdown.Image, bool) { return markdown.Image{Source: "/content/" + ref}, true }
		if err := markdown.Render([]byte(c.src), &page, anyRef); err != nil {
			t.Fatal(err)
		}
		n := strings.Count(page.String(), `<img class="qz-image"`)
		if name != "nested" && n != len(c.want) {
			t.Errorf("%s: %d references, %d <img> in %q", name, len(c.want), n, page.String())
		}
	}
}

func TestParseKeepsTheSourceSpelling(t *testing.T) {
	doc := markdown.Parse("![<b title=\"{{a}}\">](image&#58;abc)")
	want := markdown.Document{
		Destinations: []markdown.Destination{{URL: "image:abc", Raw: "image&#58;abc", Offset: strings.Index("![<b title=\"{{a}}\">](image&#58;abc)", "image"), BlankAlt: true}},
		Alts:         []markdown.Alt{{Source: "<b title=\"{{a}}\">"}},
	}
	if !reflect.DeepEqual(doc, want) {
		t.Errorf("parse = %+v, want %+v", doc, want)
	}
}

// One entry for a reference definition however often it is used, one alt text
// for a nest, and a blank image anywhere in it is noticed.
func TestParseDoesNotRepeat(t *testing.T) {
	doc := markdown.Parse(strings.Repeat("![a][d] ", 50) + "![][d] ![x ![ ](u) y](v)\n\n[d]: image:abc")
	want := []markdown.Destination{
		{URL: "image:abc", Raw: "image:abc", BlankAlt: true},
		{URL: "u", Raw: "u", BlankAlt: true},
		{URL: "v", Raw: "v"},
	}
	src := strings.Repeat("![a][d] ", 50) + "![][d] ![x ![ ](u) y](v)\n\n[d]: image:abc"
	want[0].Offset = strings.Index(src, "image:abc")
	want[1].Offset = strings.Index(src, "(u)") + 1
	want[2].Offset = strings.Index(src, "(v)") + 1
	if !reflect.DeepEqual(doc.Destinations, want) || len(doc.Alts) != 52 {
		t.Errorf("destinations = %+v, %d alts", doc.Destinations, len(doc.Alts))
	}
}

// The offset is where the spelling is in the source, which is what a caller
// replaces, however the line it is on is indented or quoted.
func TestParseOffsets(t *testing.T) {
	for _, src := range []string{
		"`image:x` ![a](image:x)",
		"> ![a](image:x)",
		"-\t![a](image:x)",
		"  - item\n\n\t![a](image:x)",
		">\t![a](image:x)",
		"text\r\n![a](image:x)\r\n",
		"![a][r]\n\n> [r]:\n> image:x",
		">\t[r]: image:x\n\n![a][r]",
		"![a](<image:x y>)",
	} {
		d := markdown.Parse(src).Destinations
		if len(d) != 1 || d[0].Offset != strings.LastIndex(src, "image:x") && d[0].Offset != strings.Index(src, "image:x y") {
			t.Errorf("%q: %+v", src, d)
		}
	}
}

// How a page shows each kind of image.
func TestRender(t *testing.T) {
	uploaded := func(ref string) (markdown.Image, bool) {
		switch ref {
		case "pic":
			return markdown.Image{Source: "/c/pic", Width: 20, Height: 40}, true
		case "gif":
			return markdown.Image{Source: "/c/gif", Still: "/c/gif?still=true"}, true
		}
		return markdown.Image{}, false
	}
	for name, c := range map[string]struct{ src, want string }{
		"uploaded": {`![a "b" <c> &amp; \*d\*](image:pic "T<")`,
			`<p><img class="qz-image" src="/c/pic" alt="a &quot;b&quot;  &amp; *d*" title="T&lt;" width="20" height="40"></p>`},
		"animated": {"![g](image:gif)", `<p><picture><source media="(prefers-reduced-motion: reduce)" srcset="/c/gif?still=true">` +
			`<img class="qz-image" src="/c/gif" alt="g" data-still="/c/gif?still=true"></picture></p>`},
		"in a link": {"[![x](image:pic)](https://example.com)",
			`<p><a href="https://example.com"><img class="qz-image" src="/c/pic" alt="x" width="20" height="40"></a></p>`},
		"no such image": {"![a {{b}}](image:nope)", `<p><span class="image-missing">a &#123;&#123;b}}</span></p>`},
		"inside alt":    {"![o ![i](image:gif)](image:pic)", `<p><img class="qz-image" src="/c/pic" alt="o i" width="20" height="40"></p>`},
		"external": {`![a <b>](https://example.com/a.png?x=1&y=2 "t")`,
			`<p><a href="https://example.com/a.png?x=1&amp;y=2" title="t">a </a></p>`},
		"external without alt": {"![](https://example.com/{{a}}.png)",
			`<p><a href="https://example.com/%7B%7Ba%7D%7D.png">https://example.com/&#123;&#123;a}}.png</a></p>`},
		"external in a link": {"[![badge](https://example.com/b.svg)](https://example.com)",
			`<p><a href="https://example.com">badge</a></p>`},
		"external nest": {"![o ![i](https://example.com/i)](https://example.com/o)",
			`<p><a href="https://example.com/o">o i</a></p>`},
		"unsafe":                 {"![x](javascript:alert(1))", `<p>x</p>`},
		"unsafe without alt":     {"![](vbscript:a)", `<p>vbscript:a</p>`},
		"relative is not loaded": {"![x](/api/v1/images/1/content)", `<p><a href="/api/v1/images/1/content">x</a></p>`},
		"nothing":                {"![]()", `<p></p>`},
	} {
		var page bytes.Buffer
		if err := markdown.Render([]byte(c.src), &page, uploaded); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(page.String()); got != c.want {
			t.Errorf("%s: %q\n got %s\nwant %s", name, c.src, got, c.want)
		}
	}
}
