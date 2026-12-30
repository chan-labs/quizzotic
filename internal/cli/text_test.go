// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"strings"
	"testing"
	"time"
)

func TestRenderTextImages(t *testing.T) {
	const base = "https://u:secret@q.example.com"
	url := "https://q.example.com/api/v1/images/a1_b_/content"
	for in, want := range map[string]string{
		"![a curve](image:a1_b_)":                   "[image: a curve] " + url,
		"See ![a [1] curve](<image:a1_b_> \"t\").":  "See [image: a [1] curve] " + url + ".",
		"![two\n*lines*](image:a1_b_)":              "[image: two lines] " + url,
		"![snake_case_name](image:a1_b_)":           "[image: snake_case_name] " + url,
		"![a curve][c]\n\n[c]: image:a1_b_":         "[image: a curve] " + url + "\n\n[c]: image:a1_b_",
		"![x\x1b\x07y](image:a1_b_)":                "[image: x\ufffd\ufffdy] " + url,
		"![a chart](https://example.com/_x_.png)":   "a chart (https://example.com/_x_.png)",
		"![](https://example.com/x.png)":            "https://example.com/x.png",
		"`![a](image:a1_b_)` stays":                 "![a](image:a1_b_) stays",
		"```\n![a](image:a1_b_)\n```":               "![a](image:a1_b_)",
		`\![a](image:a1_b_)`:                        `\!a (image:a1_b_)`,
		"![unclosed](image:a1_b_":                   "![unclosed](image:a1_b_",
		"bell\x07, escape \x1b[31m, c1 \u009b, \r.": "bell\ufffd, escape \ufffd[31m, c1 \ufffd, \ufffd.",
		"[![a](image:a1_b_)](https://example.com)":  "[image: a] " + url + " (https://example.com)",
	} {
		if got := renderText(in, base); got != want {
			t.Errorf("renderText(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

// Text built to make a naive scan quadratic still renders promptly. It is
// kept short because goldmark, which the web pages use too, is itself
// quadratic on some of it.
func TestRenderTextPathologicalImages(t *testing.T) {
	for _, unit := range []string{"![", "![a](", "![a]( \"", "`x` ![", "![a][", "![![a](u)"} {
		in := strings.Repeat(unit, 20_000/len(unit))
		start := time.Now()
		renderText(in, "https://q.example.com")
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("%q repeated took %s", unit, d)
		}
	}
}
