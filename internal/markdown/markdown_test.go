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
		"nested":             {"![o ![i](image:def)](image:abc)", []got{{"o i", "abc"}, {"i", "def"}}},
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
		var refs []got
		for _, i := range markdown.Images(c.src) {
			if ref, ok := i.Reference(); ok {
				refs = append(refs, got{i.Alt, ref})
			}
		}
		if !reflect.DeepEqual(refs, c.want) {
			t.Errorf("%s: %q = %+v, want %+v", name, c.src, refs, c.want)
		}
		// What is found is what the page shows: the same number of <img> tags,
		// but for an image flattened into another's alt text.
		var page bytes.Buffer
		if err := markdown.Convert([]byte(c.src), &page); err != nil {
			t.Fatal(err)
		}
		n := strings.Count(page.String(), `<img src="`)
		if name != "nested" && name != "external" && n != len(c.want) {
			t.Errorf("%s: %d references, %d <img> in %q", name, len(c.want), n, page.String())
		}
	}
}

func TestImagesKeepTheSourceSpelling(t *testing.T) {
	i := markdown.Images("![<b {{a}}>](image&#58;abc)")
	if len(i) != 1 || i[0].RawDestination != "image&#58;abc" || i[0].Destination != "image:abc" ||
		!strings.Contains(i[0].AltSource, "{{a}}") {
		t.Errorf("images = %+v", i)
	}
}
