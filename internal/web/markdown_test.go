// SPDX-License-Identifier: Apache-2.0

package web

import (
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/problems"
)

// Cloze markers become inputs only in text, never inside an attribute, on
// both the review page and the editor preview.
func TestBlankMarkersOnlyInText(t *testing.T) {
	const picID = "01890a5d-ac96-774b-bcce-b302099a8057"
	input := func(id string) string { return `<input name="blank_` + id + `">` }
	known := map[string]bool{"b1": true}
	cases := []struct {
		name, src, want string
	}{
		{"image alt", "![{{b1}}](image:" + picID + ")",
			`<p><img class="qz-image" src="/api/v1/images/` + picID + `/content" alt="{{b1}}"></p>`},
		{"external image", "![{{b1}}](x.png)", `<p><a href="x.png">&#123;&#123;b1}}</a></p>`},
		{"link title", `[a](http://e.com "{{b1}}")`, `<p><a href="http://e.com" title="{{b1}}">a</a></p>`},
		{"paragraph", "{{b1}}", `<p><input name="blank_b1"></p>`},
		{"padded id", "x {{ b1 }} y", `<p>x <input name="blank_b1"> y</p>`},
		{"unknown id", "{{b2}}", `<p>{{b2}}</p>`},
		{"text and attribute", `[{{b2}}](e "{{b1}}") and *{{b1}}*`,
			`<p><a href="e" title="{{b1}}">{{b2}}</a> and <em><input name="blank_b1"></em></p>`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := strings.TrimSpace(string(fillBlanks(RenderMarkdown(c.src), known, input)))
			if got != c.want {
				t.Fatalf("fillBlanks(%q)\n got %s\nwant %s", c.src, got, c.want)
			}
		})
	}

	for _, src := range []string{"![{{b1}}](image:" + picID + ")", `[a](http://e.com "{{b1}}")`} {
		got := string(buildPreview(problemForm{Type: problems.TypeCloze, Prompt: src}, RenderMarkdown).Prompt)
		if strings.Contains(got, "<span") || !strings.Contains(got, `"{{b1}}"`) {
			t.Errorf("buildPreview(%q) = %s, want the attribute unchanged", src, got)
		}
	}
	got := string(buildPreview(problemForm{Type: problems.TypeCloze, Prompt: "{{b1}}"}, RenderMarkdown).Prompt)
	if !strings.Contains(got, `<p><span class="blank">`) {
		t.Errorf("buildPreview paragraph = %s, want a blank", got)
	}
}

// Code blocks, fenced or indented, are named and can be focused to scroll
// them; the text
// "<pre>" written in a source stays text.
func TestRenderMarkdownCodeBlocksTakeFocus(t *testing.T) {
	got := string(RenderMarkdown("```go\nx\n```\n\n    y\n\n`<pre>`"))
	if n := strings.Count(got, `<pre tabindex="0" role="group" aria-label="Code block"><code`); n != 2 {
		t.Errorf("focusable code blocks = %d, want 2: %s", n, got)
	}
	if !strings.Contains(got, "<code>&lt;pre&gt;</code>") {
		t.Errorf("code span changed: %s", got)
	}
}

func TestFormatBytes(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0 bytes", 1023: "1023 bytes", 1024: "1 KiB", 1536: "1.5 KiB", 1<<20 - 1: "1 MiB",
		500 << 20: "500 MiB", 3 << 30: "3 GiB",
	} {
		if got := formatBytes(n); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
