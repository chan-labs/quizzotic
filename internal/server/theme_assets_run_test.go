// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"io"
	"net/http"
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
