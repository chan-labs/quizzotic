// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/review"
)

func (w *webAPI) liveProblem(t *testing.T, body map[string]any) problems.View {
	t.Helper()
	body["status"] = "live"
	var p problems.View
	w.mustJSON(t, "POST", "/api/v1/problems", body, http.StatusCreated, &p)
	return p
}

// cardDue is the due date of the user's only card, as the API lists it.
func (w *webAPI) cardDue(t *testing.T) time.Time {
	t.Helper()
	var page struct {
		Items []review.CardView `json:"items"`
	}
	w.mustJSON(t, "GET", "/api/v1/cards", nil, http.StatusOK, &page)
	if len(page.Items) != 1 {
		t.Fatalf("cards = %d, want 1", len(page.Items))
	}
	return page.Items[0].Due
}

// Through server.Run: the Settings page's retention override reschedules the
// card, blank input clears it again, and bad input or a missing CSRF token
// changes nothing.
func TestRunSettingsPageRetention(t *testing.T) {
	e := newRunEnv(t)
	web := e.webSession(t)
	p := web.liveProblem(t, openBody("Retention through the page"))
	for range 2 {
		web.mustJSON(t, "POST", "/api/v1/attempts", attemptBody(p, map[string]any{"text": "x"}, map[string]any{"rating": 4}), http.StatusCreated, nil)
	}
	atDefault := web.cardDue(t)

	save := func(retention string) {
		t.Helper()
		code, loc, page := web.formPost(t, "/settings", url.Values{"desired_retention": {retention}})
		if code != http.StatusSeeOther || loc != "/settings?saved=1" {
			t.Fatalf("save retention %q = %d %q (%s)", retention, code, loc, page)
		}
	}
	shows := func(retention string) {
		t.Helper()
		code, page := web.page(t, "/settings")
		if code != http.StatusOK || !strings.Contains(page, `name="desired_retention" inputmode="decimal" value="`+retention+`"`) {
			t.Fatalf("settings page = %d, want retention %s:\n%s", code, retention, page)
		}
	}

	shows("0.9")
	save("0.8")
	shows("0.8")
	lowered := web.cardDue(t)
	if !lowered.After(atDefault) {
		t.Errorf("due at 0.8 = %v, want later than %v at the default", lowered, atDefault)
	}

	for _, tc := range []struct{ in, msg string }{
		{"NaN", "must be greater than 0 and less than 1"},
		{"1.5", "must be greater than 0 and less than 1"},
	} {
		code, _, page := web.formPost(t, "/settings", url.Values{"desired_retention": {tc.in}})
		want := regexp.MustCompile(`value="` + regexp.QuoteMeta(tc.in) + `" required>\s*<span class="error">` + tc.msg + `</span>`)
		if code != http.StatusUnprocessableEntity || !want.MatchString(page) {
			t.Errorf("retention %s = %d, want 422 with the field error:\n%s", tc.in, code, page)
		}
	}

	noCSRF := &webAPI{e: web.e, cookie: web.cookie}
	if code, _, page := noCSRF.formPost(t, "/settings", url.Values{"desired_retention": {"0.7"}}); code != http.StatusForbidden {
		t.Errorf("save without CSRF = %d, want 403 (%s)", code, page)
	}
	shows("0.8")
	if got := web.cardDue(t); !got.Equal(lowered) {
		t.Errorf("due after refused saves = %v, want %v", got, lowered)
	}

	save("")
	shows("0.9")
	if got := web.cardDue(t); !got.Equal(atDefault) {
		t.Errorf("due after clearing the override = %v, want %v", got, atDefault)
	}
}

var (
	reviewProblemID = regexp.MustCompile(`name="problem_id" value="([^"]+)"`)
	reviewVersion   = regexp.MustCompile(`name="problem_version" value="(\d+)"`)
	reviewAttemptID = regexp.MustCompile(`name="attempt_id" value="([^"]+)"`)
)

func formValue(t *testing.T, re *regexp.Regexp, page string) string {
	t.Helper()
	m := re.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("page has no %s:\n%s", re, page)
	}
	return m[1]
}

// otherWebSession signs a second user in through the fake IdP.
func (e *itEnv) otherWebSession(t *testing.T) *webAPI {
	t.Helper()
	e.idp.mu.Lock()
	e.idp.webSub = "other-web-sub"
	e.idp.mu.Unlock()
	return e.webSession(t)
}

// Through server.Run: a review session is walked page by page, from the first
// card through answer and rating to the completion page, and another user
// cannot reach it.
func TestRunReviewPageSession(t *testing.T) {
	e := newRunEnv(t)
	web := e.webSession(t)
	prompts := map[string]string{}
	for _, prompt := range []string{"First review card", "Second review card"} {
		prompts[web.liveProblem(t, openBody(prompt)).ID.String()] = prompt
	}

	code, loc, out := web.formPost(t, "/review/start", url.Values{})
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/review/") {
		t.Fatalf("start = %d %q (%s)", code, loc, out)
	}
	code, card := web.page(t, loc)
	if code != http.StatusOK || !strings.Contains(card, `data-review-phase="prompt"`) || !strings.Contains(card, `id="remaining">2<`) {
		t.Fatalf("first card = %d:\n%s", code, card)
	}
	first := formValue(t, reviewProblemID, card)
	if !strings.Contains(card, prompts[first]) {
		t.Fatalf("first card does not show %q:\n%s", prompts[first], card)
	}
	answerForm := func(page string) url.Values {
		return url.Values{
			"problem_id":      {formValue(t, reviewProblemID, page)},
			"problem_version": {formValue(t, reviewVersion, page)},
			"text":            {"my answer"},
		}
	}

	other := e.otherWebSession(t)
	if uid, _ := e.userFor(t, "other-web-sub"); uid == "" {
		t.Fatal("the second login did not create a second user")
	}
	t.Run("another user gets 404", func(t *testing.T) {
		if code, page := other.page(t, loc); code != http.StatusNotFound {
			t.Errorf("GET = %d (%s)", code, page)
		}
		if code, _, page := other.formPost(t, loc+"/answer", answerForm(card)); code != http.StatusNotFound {
			t.Errorf("answer = %d (%s)", code, page)
		}
		if ids := other.attemptIDs(t); len(ids) != 0 {
			t.Errorf("other user has %d attempts", len(ids))
		}
	})

	// answerAndRate answers the card on page, rates it Easy and returns the
	// page the session shows next.
	answerAndRate := func(page string) string {
		t.Helper()
		code, result, out := web.formPost(t, loc+"/answer", answerForm(page))
		if code != http.StatusSeeOther || !strings.HasPrefix(result, loc+"/result/") {
			t.Fatalf("answer = %d %q (%s)", code, result, out)
		}
		code, resultPage := web.page(t, result)
		if code != http.StatusOK || !strings.Contains(resultPage, "secret reference answer") {
			t.Fatalf("result page = %d:\n%s", code, resultPage)
		}
		attempt := formValue(t, reviewAttemptID, resultPage)
		rating := func() url.Values { return url.Values{"attempt_id": {attempt}, "rating": {"4"}} }
		if code, body := other.page(t, result); code != http.StatusNotFound {
			t.Errorf("another user's GET result = %d (%s)", code, body)
		}
		if code, _, body := other.formPost(t, loc+"/rate", rating()); code != http.StatusNotFound {
			t.Errorf("another user's rate = %d (%s)", code, body)
		}
		code, next, out := web.formPost(t, loc+"/rate", rating())
		if code != http.StatusSeeOther || next != loc {
			t.Fatalf("rate = %d %q (%s)", code, next, out)
		}
		code, nextPage := web.page(t, next)
		if code != http.StatusOK {
			t.Fatalf("next = %d:\n%s", code, nextPage)
		}
		return nextPage
	}

	second := answerAndRate(card)
	secondID := formValue(t, reviewProblemID, second)
	if secondID == first || !strings.Contains(second, prompts[secondID]) || !strings.Contains(second, `id="remaining">1<`) {
		t.Fatalf("second card:\n%s", second)
	}
	done := answerAndRate(second)
	if !strings.Contains(done, "Review complete") || !strings.Contains(done, `id="answered">2 answered.`) {
		t.Fatalf("end of session:\n%s", done)
	}
	if got := web.attemptIDs(t); len(got) != 2 {
		t.Errorf("attempts = %d, want 2", len(got))
	}
}

// Through server.Run: a rating is taken only under the session the attempt was
// answered in, and that session must be the caller's.
func TestRunReviewRateSessionCheck(t *testing.T) {
	e := newRunEnv(t)
	web := e.webSession(t)
	for _, prompt := range []string{"First rated card", "Second rated card"} {
		web.liveProblem(t, openBody(prompt))
	}
	start := func(w *webAPI) string {
		t.Helper()
		code, loc, out := w.formPost(t, "/review/start", url.Values{})
		if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/review/") {
			t.Fatalf("start = %d %q (%s)", code, loc, out)
		}
		return loc
	}
	mine, second := start(web), start(web)
	theirs := start(e.otherWebSession(t))

	// answer answers the card the session shows and returns the result URL and
	// the form that rates that attempt.
	answer := func() (string, func() url.Values) {
		t.Helper()
		_, card := web.page(t, mine)
		code, result, out := web.formPost(t, mine+"/answer", url.Values{
			"problem_id":      {formValue(t, reviewProblemID, card)},
			"problem_version": {formValue(t, reviewVersion, card)},
			"text":            {"my answer"},
		})
		if code != http.StatusSeeOther || !strings.HasPrefix(result, mine+"/result/") {
			t.Fatalf("answer = %d %q (%s)", code, result, out)
		}
		_, page := web.page(t, result)
		attempt := formValue(t, reviewAttemptID, page)
		return result, func() url.Values { return url.Values{"attempt_id": {attempt}, "rating": {"4"}} }
	}
	rates := func(rating url.Values) {
		t.Helper()
		if code, next, out := web.formPost(t, mine+"/rate", rating); code != http.StatusSeeOther || next != mine {
			t.Fatalf("rate = %d %q, want 303 to %s (%s)", code, next, mine, out)
		}
	}

	result, rating := answer()
	for _, tc := range []struct {
		name, session string
		want          int
	}{
		{"another user's session", theirs, http.StatusNotFound},
		{"unknown session", "/review/" + rating().Get("attempt_id"), http.StatusNotFound},
		{"a different session of the same user", second, http.StatusBadRequest},
	} {
		if code, next, out := web.formPost(t, tc.session+"/rate", rating()); code != tc.want {
			t.Errorf("rate under %s = %d %q, want %d (%s)", tc.name, code, next, tc.want, out)
		}
	}
	if _, page := web.page(t, result); !strings.Contains(page, `id="rate-form"`) {
		t.Errorf("a refused rating rated the attempt:\n%s", page)
	}

	rates(rating())
	if code, page := web.page(t, mine); code != http.StatusOK || !strings.Contains(page, `id="remaining">1<`) {
		t.Fatalf("next card = %d:\n%s", code, page)
	}
	rates(rating()) // double submit

	_, last := answer()
	rates(last())
	if _, page := web.page(t, mine); !strings.Contains(page, "Review complete") {
		t.Fatalf("end of session:\n%s", page)
	}
	rates(last()) // double submit after the session completed
}
