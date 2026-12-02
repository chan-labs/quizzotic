// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/problems"
)

// postForm submits a form with the session cookie and exactly the fields given,
// so the caller decides whether a CSRF token is among them.
func (w *webAPI) postForm(t *testing.T, path string, form url.Values) reply {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, w.e.srv.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: w.cookie})
	resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{resp.StatusCode, resp.Header, b}
}

// mustPage reads a page that has to answer 200 and contain each of want.
func (w *webAPI) mustPage(t *testing.T, path string, want ...string) string {
	t.Helper()
	code, body := w.page(t, path)
	if code != http.StatusOK {
		t.Fatalf("GET %s = %d (%s)", path, code, body)
	}
	for _, s := range want {
		if !strings.Contains(body, s) {
			t.Fatalf("GET %s lacks %q:\n%s", path, s, body)
		}
	}
	return body
}

// noCSRF checks that the otherwise valid form is refused both without a CSRF
// token and with a wrong one.
func (w *webAPI) noCSRF(t *testing.T, path string, form url.Values) {
	t.Helper()
	for _, token := range []string{"", "wrong"} {
		f := url.Values{}
		for k, v := range form {
			f[k] = v
		}
		if token != "" {
			f.Set(auth.CSRFFormField, token)
		}
		if r := w.postForm(t, path, f); r.code != http.StatusForbidden {
			t.Errorf("POST %s with CSRF token %q = %d, want 403 (%s)", path, token, r.code, r.body)
		}
	}
}

// formETag is the etag hidden field of an editor page.
func formETag(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`name="etag" value="([^"]+)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("page has no etag field:\n%s", body)
	}
	return html.UnescapeString(m[1])
}

// redirectID is the ID in a 303 Location of the form <prefix><id><suffix>.
func redirectID(t *testing.T, code int, loc, body, prefix, suffix string) string {
	t.Helper()
	id, okPrefix := strings.CutPrefix(loc, prefix)
	id, okSuffix := strings.CutSuffix(id, suffix)
	if code != http.StatusSeeOther || !okPrefix || !okSuffix || id == "" {
		t.Fatalf("POST = %d %q, want 303 to %s<id>%s (%s)", code, loc, prefix, suffix, body)
	}
	return id
}

func openForm(prompt, status string) url.Values {
	return url.Values{"type": {"open"}, "prompt": {prompt}, "reference_answer": {"an answer"}, "status": {status}}
}

// Through server.Run: the Problems pages are installed. A problem is created
// and edited with the page's own forms, previewed and searched for.
func TestRunProblemPages(t *testing.T) {
	e := newRunEnv(t)
	web := e.itEnv.webSession(t)

	web.mustPage(t, "/problems/new?type=open", `action="/problems"`, `name="csrf_token" value="`+web.csrf+`"`)

	web.noCSRF(t, "/problems", openForm("Forged zebra question", "live"))
	code, loc, out := web.formPost(t, "/problems", openForm("Original zebra question", "live"))
	id := redirectID(t, code, loc, out, "/problems/", "?saved=created")
	path := "/problems/" + id
	if code, loc, out := web.formPost(t, "/problems", openForm("Unrelated giraffe question", "live")); code != http.StatusSeeOther {
		t.Fatalf("second create = %d %q (%s)", code, loc, out)
	}

	list := web.mustPage(t, "/problems?q=zebra", `href="`+path+`"`, "Original zebra question")
	for _, not := range []string{"giraffe", "Forged"} {
		if strings.Contains(list, not) {
			t.Errorf("search for zebra lists %q:\n%s", not, list)
		}
	}

	opened := formETag(t, web.mustPage(t, path, "Original zebra question"))
	edit := func(prompt, etag string) url.Values {
		f := openForm(prompt, "live")
		f.Set("etag", etag)
		f.Set("change_kind", "minor")
		return f
	}
	web.noCSRF(t, path, edit("Forged zebra question", opened))
	if code, loc, out := web.formPost(t, path, edit("Second zebra question", opened)); code != http.StatusSeeOther || loc != path+"?saved=edited" {
		t.Fatalf("edit = %d %q (%s)", code, loc, out)
	}
	// The form opened before that save is now stale.
	if code, _, out := web.formPost(t, path, edit("Stale zebra question", opened)); code != http.StatusConflict || !strings.Contains(out, "Edit conflict") {
		t.Fatalf("stale edit = %d, want 409 with the conflict message (%s)", code, out)
	}
	current := web.mustPage(t, path, "Second zebra question")
	if strings.Contains(current, "Stale zebra") || strings.Contains(current, "Forged zebra") {
		t.Fatalf("refused edit was saved:\n%s", current)
	}
	fresh := formETag(t, current)
	if code, loc, out := web.formPost(t, path, edit("Third zebra question", fresh)); code != http.StatusSeeOther || loc != path+"?saved=edited" {
		t.Fatalf("fresh edit = %d %q (%s)", code, loc, out)
	}
	web.mustPage(t, path+"?saved=edited", "Third zebra question", "Saved as a new version.")

	preview := url.Values{"type": {"open"}, "prompt": {"A **bold** claim"}}
	web.noCSRF(t, "/problems/preview", preview)
	preview.Set(auth.CSRFFormField, web.csrf)
	r := web.postForm(t, "/problems/preview", preview)
	if r.code != http.StatusOK || !strings.HasPrefix(r.header.Get("Content-Type"), "text/html") || !strings.Contains(string(r.body), "<strong>bold</strong>") {
		t.Errorf("preview = %d %q (%s)", r.code, r.header.Get("Content-Type"), r.body)
	}
}

// Through server.Run: the drafts inbox is installed; its inline edit and bulk
// publish forms work and are CSRF-protected.
func TestRunDraftPages(t *testing.T) {
	e := newRunEnv(t)
	web := e.itEnv.webSession(t)

	code, loc, out := web.formPost(t, "/problems", openForm("Unfinished walrus question", "draft"))
	id := redirectID(t, code, loc, out, "/problems/", "?saved=created")
	editPath := "/drafts/" + id + "/edit"
	web.mustPage(t, "/drafts", "Unfinished walrus question", `action="`+editPath+`"`, `action="/drafts/bulk"`)

	web.noCSRF(t, editPath, url.Values{"prompt": {"Forged walrus question"}})
	if code, loc, out := web.formPost(t, editPath, url.Values{"prompt": {"Finished walrus question"}}); code != http.StatusSeeOther || loc != "/drafts" {
		t.Fatalf("draft edit = %d %q (%s)", code, loc, out)
	}
	web.mustPage(t, "/drafts", "Finished walrus question")

	publish := url.Values{"action": {"publish"}, "id": {id}}
	web.noCSRF(t, "/drafts/bulk", publish)
	web.mustPage(t, "/drafts", "Finished walrus question") // still a draft
	if code, loc, out := web.formPost(t, "/drafts/bulk", publish); code != http.StatusSeeOther || loc != "/drafts?action=publish&done=1&failed=0" {
		t.Fatalf("bulk publish = %d %q (%s)", code, loc, out)
	}
	web.mustPage(t, "/drafts", "No drafts waiting.")
	web.mustPage(t, "/problems?status=live", "Finished walrus question")
}

// Through server.Run: the Quizzes pages are installed. A quiz is created,
// filled, saved and started with the pages' own forms.
func TestRunQuizPages(t *testing.T) {
	e := newRunEnv(t)
	web := e.itEnv.webSession(t)

	var ids []string
	for _, prompt := range []string{"First otter question", "Second otter question"} {
		code, loc, out := web.formPost(t, "/problems", openForm(prompt, "live"))
		ids = append(ids, redirectID(t, code, loc, out, "/problems/", "?saved=created"))
	}

	web.mustPage(t, "/quizzes/new", `action="/quizzes"`, "First otter question", "Second otter question")
	create := url.Values{"title": {"Otter quiz"}, "status": {"draft"}}
	web.noCSRF(t, "/quizzes", create)
	if body := web.mustPage(t, "/quizzes"); strings.Contains(body, "Otter quiz") {
		t.Fatalf("forged create made a quiz:\n%s", body)
	}
	code, loc, out := web.formPost(t, "/quizzes", create)
	id := redirectID(t, code, loc, out, "/quizzes/", "?notice=created")
	path := "/quizzes/" + id
	web.mustPage(t, "/quizzes", `href="`+path+`"`, "Otter quiz")

	edit := web.mustPage(t, path, `action="`+path+`"`, `action="`+path+`/start"`, "No items yet.", `name="add" value="`+ids[0]+`"`)
	save := url.Values{"title": {"Otter quiz"}, "status": {"live"}, "etag": {formETag(t, edit)}, "add": ids}
	web.noCSRF(t, path, save)
	if code, loc, out := web.formPost(t, path, save); code != http.StatusSeeOther || loc != path+"?notice=saved" {
		t.Fatalf("save = %d %q (%s)", code, loc, out)
	}
	web.mustPage(t, path+"?notice=saved", "Quiz saved.", `name="item" value="`+ids[0]+`"`, `name="item" value="`+ids[1]+`"`)

	start := url.Values{"order": {"ordered"}}
	web.noCSRF(t, path+"/start", start)
	code, loc, out = web.formPost(t, path+"/start", start)
	redirectID(t, code, loc, out, "/review/", "")
	web.mustPage(t, loc, "First otter question")
}

// Through server.Run: another user's problem and quiz are 404 on every page
// route that names them, and are not listed.
func TestRunProblemAndQuizPagesHideOtherUsers(t *testing.T) {
	e := newRunEnv(t)
	web := e.itEnv.webSession(t) // the "web-sub" user

	// "author-sub" (e.human) is the other owner.
	create := func(path string, body map[string]any) reply {
		t.Helper()
		r := e.req(t, "POST", path, e.human, body, nil)
		if r.code != http.StatusCreated {
			t.Fatalf("create %s = %d (%s)", path, r.code, r.body)
		}
		return r
	}
	body := openBody("Secret narwhal question")
	body["status"] = "live"
	p := decodeReply[problems.View](t, create("/problems", body))
	d := decodeReply[problems.View](t, create("/problems", openBody("Secret narwhal draft")))
	qr := create("/quizzes", map[string]any{"title": "Secret narwhal quiz"})
	q := decodeReply[quizJSON](t, qr)

	problemPath, quizPath := "/problems/"+p.ID.String(), "/quizzes/"+q.ID
	for _, path := range []string{problemPath, quizPath} {
		if code, out := web.page(t, path); code != http.StatusNotFound || strings.Contains(out, "narwhal") {
			t.Errorf("GET %s of another user = %d, want 404 (%s)", path, code, out)
		}
	}
	edit := openForm("Hijacked", "live")
	edit.Set("etag", p.ETag())
	for path, form := range map[string]url.Values{
		problemPath:                          edit,
		quizPath:                             {"title": {"Hijacked"}, "status": {"live"}, "etag": {qr.header.Get("ETag")}},
		quizPath + "/start":                  {"order": {"ordered"}},
		"/drafts/" + d.ID.String() + "/edit": {"prompt": {"Hijacked"}},
	} {
		if code, _, out := web.formPost(t, path, form); code != http.StatusNotFound {
			t.Errorf("POST %s of another user = %d, want 404 (%s)", path, code, out)
		}
	}
	for _, path := range []string{"/problems", "/problems?q=narwhal", "/drafts", "/quizzes", "/quizzes/new"} {
		// The search box echoes the query, so look for the stored text.
		if out := web.mustPage(t, path); strings.Contains(out, "Secret narwhal") {
			t.Errorf("GET %s lists another user's data:\n%s", path, out)
		}
	}
}
