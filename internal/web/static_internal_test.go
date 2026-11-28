// SPDX-License-Identifier: Apache-2.0

package web

import (
	"regexp"
	"testing"
	"testing/fstest"
)

// The "static" URL is derived from the asset's bytes: same bytes, same URL;
// different bytes, a different URL. Unknown names are an error.
func TestStaticURLFollowsContent(t *testing.T) {
	urlOf := func(body string) string {
		t.Helper()
		h, err := newStaticHandler(fstest.MapFS{"app.css": {Data: []byte(body)}})
		if err != nil {
			t.Fatal(err)
		}
		u, err := h.url("app.css")
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	a, again, b := urlOf("body{color:red}"), urlOf("body{color:red}"), urlOf("body{color:blue}")
	if !regexp.MustCompile(`^/static/app\.css\?v=[0-9a-f]{8}$`).MatchString(a) {
		t.Fatalf("url = %q", a)
	}
	if a != again {
		t.Fatalf("same bytes gave %q and %q", a, again)
	}
	if a == b {
		t.Fatalf("changed bytes kept URL %q", a)
	}
	h, _ := newStaticHandler(fstest.MapFS{})
	if _, err := h.url("nope.css"); err == nil {
		t.Fatal("unknown asset gave no error")
	}
}
