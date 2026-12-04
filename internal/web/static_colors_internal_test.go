// SPDX-License-Identifier: Apache-2.0

package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// Colours live in tokens.css. The one exception is the documented
// error-on-raised override in app.css.
func TestStaticCSSColoursComeFromTokens(t *testing.T) {
	literal := regexp.MustCompile(`(?i)#[0-9a-f]{3,8}\b|\b(rgba?|hsla?|hwb|lab|lch|oklab|oklch)\(|:[^;{}]*\b(white|black|red|green|blue|gr[ae]y|orange)\b`)
	comment := regexp.MustCompile(`(?s)/\*.*?\*/`)
	files, err := fs.Glob(staticFS, "static/*.css")
	if err != nil || len(files) == 0 {
		t.Fatalf("no stylesheets: %v", err)
	}
	for _, name := range files {
		if name == "static/tokens.css" {
			continue
		}
		body, err := fs.ReadFile(staticFS, name)
		if err != nil {
			t.Fatal(err)
		}
		css := comment.ReplaceAllString(string(body), "")
		if name == "static/app.css" {
			css = strings.Replace(css, "--error-on-raised: #ea6e80;", "", 1)
		}
		if got := literal.FindAllString(css, -1); got != nil {
			t.Errorf("%s has colour literals %q; use a token", name, got)
		}
	}
}
