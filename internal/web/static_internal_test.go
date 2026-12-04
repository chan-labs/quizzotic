// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"net/http/httptest"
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

// A file whose name carries its own content hash is immutable without ?v=; a
// name with another hash revalidates.
func TestStaticContentNamedFilesAreImmutable(t *testing.T) {
	named := "/f.795ea3ef.woff2" // HASH starts the SHA-256 of "font"
	h, err := newStaticHandler(fstest.MapFS{
		named[1:]:          {Data: []byte("font")},
		"f.00000000.woff2": {Data: []byte("font")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		named:               staticImmutable,
		"/f.00000000.woff2": staticRevalidate,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, name, nil))
		if got := rec.Header().Get("Cache-Control"); got != want {
			t.Errorf("%s Cache-Control = %q, want %q", name, got, want)
		}
		if got := rec.Header().Get("Content-Type"); got != "font/woff2" {
			t.Errorf("%s Content-Type = %q", name, got)
		}
	}
}
