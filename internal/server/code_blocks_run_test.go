// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// Through server.Run: the pages that show Markdown name their code blocks and
// load the script that manages the blocks' tab stops.
func TestRunCodeBlockPages(t *testing.T) {
	e := newRunEnv(t)
	web := e.itEnv.webSession(t)

	code, loc, out := web.formPost(t, "/problems", openForm("Read this:\n\n```\nx := 1\n```", "live"))
	id := redirectID(t, code, loc, out, "/problems/", "?saved=created")
	code, loc, out = web.formPost(t, "/quizzes", url.Values{"title": {"Code quiz"}, "status": {"live"}, "add": {id}})
	quiz := redirectID(t, code, loc, out, "/quizzes/", "?notice=created")
	code, review, out := web.formPost(t, "/quizzes/"+quiz+"/start", url.Values{"order": {"ordered"}})
	redirectID(t, code, review, out, "/review/", "")

	script := regexp.MustCompile(`<script src="(/static/code-blocks\.js\?v=[0-9a-f]{8})" defer></script>`)
	var src string
	for _, path := range []string{"/problems/" + id, review} {
		body := web.mustPage(t, path, `<pre tabindex="0" role="group" aria-label="Code block">`)
		m := script.FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("GET %s does not load code-blocks.js:\n%s", path, body)
		}
		src = m[1]
	}
	r := e.itEnv.do(t, http.MethodGet, src, nil, "")
	if r.code != http.StatusOK || !strings.Contains(r.header.Get("Content-Type"), "javascript") {
		t.Fatalf("GET %s = %d %q", src, r.code, r.header.Get("Content-Type"))
	}
}
