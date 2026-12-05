// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"io"
	"net/http"
	"path"
	"regexp"
	"strings"
	"testing"
)

// Pages served by server.Run load the design tokens before app.css, which
// aliases them, and the tokens file is served as a versioned asset.
func TestRunPagesLinkDesignTokensBeforeAppCSS(t *testing.T) {
	e := newRunEnv(t)
	web := e.itEnv.webSession(t)
	code, body := web.page(t, "/")
	if code != http.StatusOK {
		t.Fatalf("GET / = %d (%s)", code, body)
	}
	m := regexp.MustCompile(`href="(/static/tokens\.css\?v=[0-9a-f]{8})"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("page has no versioned tokens.css link:\n%s", body)
	}
	if strings.Index(body, m[1]) > strings.Index(body, "/static/app.css") {
		t.Fatal("tokens.css must be linked before app.css")
	}
	resp, err := http.Get(e.srv.URL + m[1])
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	css, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") {
		t.Fatalf("GET %s = %d %q", m[1], resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	for _, want := range []string{"--ds-bg:", "--ds-acct:", "prefers-color-scheme: dark"} {
		if !strings.Contains(string(css), want) {
			t.Errorf("tokens.css lacks %q", want)
		}
	}
}

// Pages served by server.Run can load the self-hosted fonts under their CSP:
// every @font-face URL in tokens.css is same-origin, served as an immutable
// woff2, and each family's licence ships with it.
func TestRunServesSelfHostedFonts(t *testing.T) {
	e := newRunEnv(t)
	get := func(p string) (http.Header, string) {
		t.Helper()
		r := e.itEnv.do(t, http.MethodGet, p, nil, "")
		if r.code != http.StatusOK {
			t.Fatalf("GET %s = %d", p, r.code)
		}
		return r.header, string(r.body)
	}
	_, css := get("/static/tokens.css")
	urls := regexp.MustCompile(`url\("([^"]+)"\)`).FindAllStringSubmatch(css, -1)
	if len(urls) != 2 {
		t.Fatalf("tokens.css has %d font URLs, want 2", len(urls))
	}
	for _, m := range urls {
		if !strings.HasPrefix(m[1], "fonts/") {
			t.Fatalf("font URL %q is not under /static/fonts/", m[1])
		}
		hdr, body := get("/static/" + m[1])
		if !strings.HasPrefix(body, "wOF2") || hdr.Get("Content-Type") != "font/woff2" {
			t.Errorf("%s: not served as woff2 (%q)", m[1], hdr.Get("Content-Type"))
		}
		if cc := hdr.Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
			t.Errorf("%s Cache-Control = %q: is the hash in the file name current?", m[1], cc)
		}
		if _, licence := get("/static/" + path.Dir(m[1]) + "/OFL.txt"); !strings.Contains(licence, "SIL OPEN FONT LICENSE") {
			t.Errorf("%s: no OFL licence text beside it", m[1])
		}
	}
	// The policy stays 'self' only; font-src falls back to default-src.
	page := e.itEnv.do(t, http.MethodGet, "/", nil, e.itEnv.webSession(t).cookie)
	want := "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'"
	if got := page.header.Get("Content-Security-Policy"); page.code != http.StatusOK || got != want {
		t.Errorf("GET / = %d, CSP = %q, want %q", page.code, got, want)
	}
}
