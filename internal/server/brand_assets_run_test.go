// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Pages served by server.Run link the SVG icon and show the logomark in the
// header, all three files are served as immutable same-origin SVG, and
// /favicon.ico leads to the icon without a session.
func TestRunServesBrandIconAndHeaderMark(t *testing.T) {
	e := newRunEnv(t)
	web := e.itEnv.webSession(t)
	code, body := web.page(t, "/")
	if code != http.StatusOK {
		t.Fatalf("GET / = %d (%s)", code, body)
	}
	find := func(pattern string) string {
		t.Helper()
		m := regexp.MustCompile(pattern).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("page does not match %s:\n%s", pattern, body)
		}
		return m[1]
	}
	icon := find(`<link rel="icon" type="image/svg\+xml" href="(/static/brand/favicon\.svg\?v=[0-9a-f]{8})">`)
	light := find(`<img class="mark-light" src="(/static/brand/logomark\.svg\?v=[0-9a-f]{8})" alt=""`)
	dark := find(`<img class="mark-dark" src="(/static/brand/logomark-dark\.svg\?v=[0-9a-f]{8})" alt=""`)
	find(`(?s)<a class="brand" href="/">.*?(Quizzotic)\s*</a>`) // the link's accessible name

	for _, p := range []string{icon, light, dark} {
		r := e.itEnv.do(t, http.MethodGet, p, nil, "")
		if r.code != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "image/svg+xml") {
			t.Errorf("GET %s = %d %q", p, r.code, r.header.Get("Content-Type"))
		}
		if cc := r.header.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
			t.Errorf("GET %s Cache-Control = %q", p, cc)
		}
		if !strings.Contains(string(r.body), "<svg") {
			t.Errorf("GET %s is not an SVG", p)
		}
	}

	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(e.srv.URL + "/favicon.ico")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != icon {
		t.Fatalf("GET /favicon.ico = %d to %q, want 302 to %q", resp.StatusCode, resp.Header.Get("Location"), icon)
	}
}
