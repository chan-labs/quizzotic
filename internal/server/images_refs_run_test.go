// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/seed"
	"github.com/chan-labs/quizzotic/internal/seedrun"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

func refOpen(prompt, reference string) map[string]any {
	return map[string]any{"type": "open", "prompt": prompt,
		"payload": map[string]any{"reference_answer": reference}}
}

func refCloze(prompt string) map[string]any {
	return map[string]any{"type": "cloze", "prompt": prompt,
		"payload": map[string]any{"blanks": []map[string]any{{"id": "a", "accepted": []string{"x"}}}}}
}

func refMCQ(prompt, explanation string) map[string]any {
	return map[string]any{"type": "mcq", "prompt": prompt, "explanation": explanation, "payload": map[string]any{
		"choices": []map[string]any{{"id": "1", "text": "![](image:plain-text)"}, {"id": "2", "text": "no"}},
		"correct": []string{"1"}}}
}

func (e *imgEnv) newImage(t *testing.T, tok string, seed uint64) string {
	t.Helper()
	return e.upload(t, tok, testimage.PNG(4, 4, seed), http.StatusCreated).ID
}

// otherToken is a second user's.
func (e *imgEnv) otherToken() string {
	return e.idp.access("quizzotic-cli", "other-sub", with("name", "Other"), with("email", "other@example.com"))
}

// refs lists "version:image" for each reference of the problem.
func (e *imgEnv) refs(t *testing.T, id domain.ID) []string {
	t.Helper()
	refs, err := e.st.Images().Refs(t.Context(), e.owner(t), id)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, r := range refs {
		out = append(out, string(rune('0'+r.Version))+":"+r.ImageID.String())
	}
	return out
}

func (e *imgEnv) image(t *testing.T, id string) images.Image {
	t.Helper()
	parsed, err := domain.ParseID(id)
	if err != nil {
		t.Fatal(err)
	}
	img, err := e.st.Images().Get(t.Context(), e.owner(t), parsed)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

// wantFields asserts a 422 with exactly these "field: detail" errors.
func wantFields(t *testing.T, r reply, want ...string) {
	t.Helper()
	p := r.wantProblem(t, http.StatusUnprocessableEntity, "validation")
	var got []string
	for _, f := range p.Errors {
		got = append(got, f.Field+": "+f.Detail)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("errors =\n%q\nwant\n%q", got, want)
	}
}

func unknownImage(field, id string) string {
	return field + ": image:" + id + " is not one of your uploaded images"
}

const (
	needsAlt    = ": an image: reference needs alt text"
	markerInAlt = "prompt: a {{blank_id}} marker cannot be inside an image's alt text"
)

// Every 422 case of the spec, on create, batch create and edit.
func TestRunImageReferenceValidation(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	mine := e.newImage(t, e.human, 1)
	theirs := e.newImage(t, e.otherToken(), 2)
	unknown := domain.NewIDGenerator(domain.SystemClock{}).New().String()

	owner := e.owner(t)
	ids := domain.NewIDGenerator(domain.SystemClock{})
	notReady := map[images.State]string{}
	for i, state := range []images.State{images.StatePending, images.StateDeleting} {
		img := images.Image{ID: ids.New(), OwnerID: owner, SHA256: strings.Repeat(string(rune('a'+i)), 64),
			MediaType: "image/png", Bytes: 1, Width: 1, Height: 1, Frames: 1, State: state,
			UnreferencedSince: time.Now().UTC(), CreatedAt: time.Now().UTC(),
			CreatedBy: domain.Actor{Kind: domain.ActorHuman, UserID: owner}}
		if err := e.st.Images().Insert(t.Context(), owner, img); err != nil {
			t.Fatal(err)
		}
		notReady[state] = img.ID.String()
	}

	ref := func(id string) string { return "![a curve](image:" + id + ")" }
	cases := map[string]struct {
		body map[string]any
		want []string
	}{
		"empty alt in the prompt": {refMCQ("![](image:"+mine+")", ""), []string{"prompt" + needsAlt}},
		"blank alt":               {refMCQ("![ &nbsp; ](image:"+mine+")", ""), []string{"prompt" + needsAlt}},
		"empty alt in the explanation": {refMCQ("q", "![](image:"+mine+")"),
			[]string{"explanation" + needsAlt}},
		"empty alt in the reference answer": {refOpen("q", "![](image:"+mine+")"),
			[]string{"payload.reference_answer" + needsAlt}},
		"unknown image":        {refMCQ(ref(unknown), ""), []string{unknownImage("prompt", unknown)}},
		"another user's image": {refMCQ(ref(theirs), ""), []string{unknownImage("prompt", theirs)}},
		"pending image": {refMCQ("q", ref(notReady[images.StatePending])),
			[]string{unknownImage("explanation", notReady[images.StatePending])}},
		"deleting image": {refOpen("q", ref(notReady[images.StateDeleting])),
			[]string{unknownImage("payload.reference_answer", notReady[images.StateDeleting])}},
		"not an ID":       {refMCQ("![a](image:curve.png)", ""), []string{unknownImage("prompt", "curve.png")}},
		"reference style": {refMCQ("![a][c]\n\n[c]: image:"+theirs, ""), []string{unknownImage("prompt", theirs)}},
		"marker in an uploaded image's alt": {refCloze("![{{a}}](image:" + mine + ")"),
			[]string{markerInAlt}},
		"marker in an external image's alt": {refCloze("{{a}} ![and {{a}}](https://example.com/c.png)"),
			[]string{markerInAlt, "prompt: marker {{a}} appears 2 times; each blank may be used once"}},
	}
	// A problem to edit into each of them.
	existing := map[string]problems.View{}
	for _, b := range []map[string]any{refMCQ("q", ""), refOpen("q", "r"), refCloze("{{a}}")} {
		existing[b["type"].(string)] = e.create(t, e.human, b)
	}
	total := len(existing)

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			wantFields(t, e.req(t, "POST", "/problems", e.human, c.body, nil), c.want...)

			p := existing[c.body["type"].(string)]
			path := "/problems/" + p.ID.String()
			edit := map[string]any{"change_kind": "major", "prompt": c.body["prompt"],
				"explanation": c.body["explanation"], "payload": c.body["payload"]}
			if edit["explanation"] == nil {
				edit["explanation"] = ""
			}
			r := e.req(t, "PATCH", path, e.human, edit, map[string]string{"If-Match": p.ETag()})
			wantFields(t, r, c.want...)

			batch := map[string]any{"items": []map[string]any{refMCQ(ref(mine), ""), c.body}}
			var want []string
			for _, w := range c.want {
				want = append(want, "items[1]."+w)
			}
			wantFields(t, e.req(t, "POST", "/problems/batch", e.human, batch, nil), want...)

			if got := decodeReply[problems.View](t, e.req(t, "GET", path, e.human, nil, nil)); got.Version != 1 {
				t.Errorf("a refused edit wrote version %d", got.Version)
			}
			if got := e.refs(t, p.ID); len(got) != 0 {
				t.Errorf("a refused edit left references %v", got)
			}
		})
	}
	if n := len(e.list(t, e.human, url.Values{}).Items); n != total {
		t.Errorf("refused writes left %d problems, want %d", n, total)
	}
	// Choices are plain text, code is not an image and external images are
	// accepted, whatever their alt.
	e.create(t, e.human, refMCQ("`![](image:x)`\n\n```\n![](image:x)\n```", "![](https://example.com/c.png)"))
	e.create(t, e.human, refCloze("{{a}} ![](https://example.com/c.png)"))
}

// References are written per version and kept by every version until the
// problem is deleted, which releases all of them and leaves the attempts.
func TestRunImageReferenceLifecycle(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	one, two, shared := e.newImage(t, e.human, 1), e.newImage(t, e.human, 2), e.newImage(t, e.human, 3)
	md := func(id string) string { return "![a curve](image:" + id + ")" }

	p := e.create(t, e.human, refMCQ(md(one)+" "+md(one), md(shared)))
	batch := e.req(t, "POST", "/problems/batch", e.agent, map[string]any{"items": []map[string]any{
		refOpen("q", md(shared)), refCloze("{{a}} " + md(two)),
	}}, nil)
	if batch.code != http.StatusCreated {
		t.Fatalf("batch = %d (%s)", batch.code, batch.body)
	}
	others := decodeReply[struct {
		Items []problems.View `json:"items"`
	}](t, batch).Items

	sorted := func(s ...string) []string { slices.Sort(s); return s }
	if got, want := e.refs(t, p.ID), sorted("1:"+one, "1:"+shared); !slices.Equal(got, want) {
		t.Fatalf("v1 refs = %v, want %v", got, want)
	}
	if got := e.refs(t, others[0].ID); !slices.Equal(got, []string{"1:" + shared}) {
		t.Fatalf("batch refs = %v", got)
	}
	if got := e.refs(t, others[1].ID); !slices.Equal(got, []string{"1:" + two}) {
		t.Fatalf("batch refs = %v", got)
	}

	path := "/problems/" + p.ID.String()
	patch := func(etag string, body map[string]any) (problems.View, string) {
		t.Helper()
		body["change_kind"] = "minor"
		r := e.req(t, "PATCH", path, e.human, body, map[string]string{"If-Match": etag})
		if r.code != http.StatusOK {
			t.Fatalf("edit = %d (%s)", r.code, r.body)
		}
		v := decodeReply[problems.View](t, r)
		return v, r.header.Get("ETag")
	}
	// v2 changes nothing about images; v3 swaps one for another; v4 has none.
	_, etag := patch(p.ETag(), map[string]any{"source": "a book"})
	_, etag = patch(etag, map[string]any{"prompt": md(two), "explanation": ""})
	v, last := patch(etag, map[string]any{"prompt": "no image now"})
	want := sorted("1:"+one, "1:"+shared, "2:"+one, "2:"+shared, "3:"+two)
	if got := e.refs(t, p.ID); v.Version != 4 || !slices.Equal(got, want) {
		t.Fatalf("refs after edits = %v, want %v", got, want)
	}
	r := e.req(t, "POST", path+"/publish", e.human, nil, map[string]string{"If-Match": last})
	if r.code != http.StatusOK {
		t.Fatalf("publish = %d (%s)", r.code, r.body)
	}
	a := e.answer(t, e.human, map[string]any{"problem_id": p.ID, "problem_version": 4,
		"response": map[string]any{"selected": []string{"1"}}, "latency_ms": 5})
	if a.code != http.StatusCreated {
		t.Fatalf("answer = %d (%s)", a.code, a.body)
	}
	r = e.req(t, "POST", path+"/archive", e.human, nil, map[string]string{"If-Match": r.header.Get("ETag")})
	if r.code != http.StatusOK || !slices.Equal(e.refs(t, p.ID), want) {
		t.Fatalf("archiving = %d, refs %v; an archived problem keeps its images", r.code, e.refs(t, p.ID))
	}

	before := map[string]time.Time{}
	for _, id := range []string{one, two, shared} {
		before[id] = e.image(t, id).UnreferencedSince
	}
	time.Sleep(5 * time.Millisecond)
	start := time.Now().Truncate(time.Millisecond)
	if d := e.req(t, "DELETE", path, e.human, nil, map[string]string{"If-Match": r.header.Get("ETag")}); d.code != http.StatusNoContent {
		t.Fatalf("delete = %d (%s)", d.code, d.body)
	}
	if got := e.refs(t, p.ID); len(got) != 0 {
		t.Errorf("refs after delete = %v", got)
	}
	// one had no other user; two and shared still have one, so their grace
	// periods have not started.
	if got := e.image(t, one).UnreferencedSince; got.Before(start) {
		t.Errorf("released image: unreferenced_since = %v, want from %v", got, start)
	}
	for _, id := range []string{two, shared} {
		if got := e.image(t, id).UnreferencedSince; !got.Equal(before[id]) {
			t.Errorf("image still in use: unreferenced_since moved from %v to %v", before[id], got)
		}
	}
	list := e.req(t, "GET", "/attempts", e.human, nil, nil)
	if list.code != http.StatusOK || !strings.Contains(string(list.body), p.ID.String()) {
		t.Errorf("attempts after delete = %d %s", list.code, list.body)
	}
	for _, o := range others {
		d := e.req(t, "DELETE", "/problems/"+o.ID.String(), e.human, nil, map[string]string{"If-Match": o.ETag()})
		if d.code != http.StatusNoContent {
			t.Fatalf("delete = %d (%s)", d.code, d.body)
		}
	}
	for _, id := range []string{two, shared} {
		if got := e.image(t, id).UnreferencedSince; got.Before(start) {
			t.Errorf("released image %s: unreferenced_since = %v", id, got)
		}
	}
}

// Problems with external images stay editable, and the review and editor pages
// name no other origin that the Content-Security-Policy would let load.
func TestRunImagesExternalAndPages(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	id := e.newImage(t, e.human, 1)
	web := e.webSession(t)

	ext := e.create(t, e.human, refMCQ("![](https://tracker.example.net/a.png) ![x](//tracker.example.net/b.png)", ""))
	r := e.req(t, "PATCH", "/problems/"+ext.ID.String(), e.human,
		map[string]any{"change_kind": "minor", "explanation": "more"}, map[string]string{"If-Match": ext.ETag()})
	if r.code != http.StatusOK {
		t.Fatalf("edit of a problem with external images = %d (%s)", r.code, r.body)
	}

	// The browser's own user: an image of theirs in a cloze prompt, reviewed
	// and answered.
	var mine struct{ ID string }
	web.mustJSON(t, "POST", "/api/v1/images", map[string]string{
		"data": base64.StdEncoding.EncodeToString(testimage.PNG(4, 4, 9))}, http.StatusCreated, &mine)
	f := url.Values{"type": {"cloze"}, "prompt": {"![a curve](image:" + mine.ID + ") ![out](https://tracker.example.net/c.png) {{a}}"},
		"blank_id": {"a"}, "blank_accepted": {"x"}, "status": {"live"}}
	code, loc, out := web.formPost(t, "/problems", f)
	pid := redirectID(t, code, loc, out, "/problems/", "?saved=created")

	code, loc, out = web.formPost(t, "/review/start", url.Values{})
	if code != http.StatusSeeOther {
		t.Fatalf("start = %d (%s)", code, out)
	}
	page := e.do(t, "GET", loc, nil, web.cookie)
	if page.code != http.StatusOK || !strings.Contains(string(page.body), `alt="a curve"`) ||
		!strings.Contains(string(page.body), `name="blank_a"`) {
		t.Fatalf("review page = %d (%s)", page.code, page.body)
	}
	// Answering works with both kinds of image on the result page.
	sid := strings.TrimPrefix(loc, "/review/")
	code, result, out := web.formPost(t, "/review/"+sid+"/answer", url.Values{"problem_id": {pid},
		"problem_version": {"1"}, "blank_a": {"x"}, "latency_ms": {"5"}})
	if code != http.StatusSeeOther {
		t.Fatalf("answer = %d (%s)", code, out)
	}
	if got := e.do(t, "GET", result, nil, web.cookie); got.code != http.StatusOK {
		t.Fatalf("result page = %d (%s)", got.code, got.body)
	}
	const csp = "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'"
	for _, path := range []string{loc, result, "/problems/" + pid} {
		got := e.do(t, "GET", path, nil, web.cookie)
		if got.code != http.StatusOK || got.header.Get("Content-Security-Policy") != csp {
			t.Errorf("GET %s = %d, CSP %q", path, got.code, got.header.Get("Content-Security-Policy"))
		}
	}

	// The editor and the drafts inbox show the same refusals.
	bad := url.Values{"type": {"open"}, "prompt": {"![](image:" + id + ")"}, "reference_answer": {"r"}, "status": {"draft"}}
	code, _, out = web.formPost(t, "/problems", bad)
	if code != http.StatusUnprocessableEntity || !strings.Contains(out, "an image: reference needs alt text") {
		t.Errorf("editor create = %d (%s)", code, out)
	}
	code, loc, out = web.formPost(t, "/problems", openForm("a draft", "draft"))
	did := redirectID(t, code, loc, out, "/problems/", "?saved=created")
	code, _, out = web.formPost(t, "/drafts/"+did+"/edit", url.Values{"prompt": {"![](image:" + mine.ID + ")"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(out, "an image: reference needs alt text") {
		t.Errorf("draft edit = %d (%s)", code, out)
	}
}

// The duplicate check compares alt text and ignores image IDs.
func TestRunImagesSimilar(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	a, b := e.newImage(t, e.human, 1), e.newImage(t, e.human, 2)
	p := e.create(t, e.human, refOpen("![forgetting curve](image:"+a+")", "![decay](image:"+a+")"))
	score := func(prompt string, answers ...string) float64 {
		t.Helper()
		r := e.req(t, "POST", "/problems/similar", e.human, map[string]any{"prompt": prompt, "answers": answers}, nil)
		if r.code != http.StatusOK {
			t.Fatalf("similar = %d (%s)", r.code, r.body)
		}
		res := decodeReply[problems.SimilarResult](t, r)
		for _, it := range res.Items {
			if it.Problem.ID == p.ID {
				return it.Score
			}
		}
		return 0
	}
	if got := score("![forgetting curve](image:"+b+")", "![decay][d]\n\n[d]: image:"+b); got != 0.75 {
		// The one token more is the reference definition's label, "d".
		t.Errorf("same alt, other image = %v, want 0.75", got)
	}
	if got := score("forgetting curve", "decay"); got != 1 {
		t.Errorf("alt text alone = %v, want 1", got)
	}
}

// Seeding writes through the same rules and records the same references.
func TestRunImagesSeeded(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	id := e.newImage(t, e.human, 1)
	file := func(prompt string) *seed.File {
		return &seed.File{Version: 1, Problems: []seed.Problem{{Key: "p", Type: "open", Prompt: prompt,
			Payload: map[string]any{"reference_answer": "r"}}}}
	}
	_, err := seedrun.ApplyFile(t.Context(), e.st, e.owner(t), file("![](image:"+id+")"))
	if err == nil || !strings.Contains(err.Error(), "needs alt text") {
		t.Fatalf("seed with empty alt = %v", err)
	}
	for _, prompt := range []string{"![one](image:" + id + ")", "![two](image:" + id + ")"} {
		if _, err := seedrun.ApplyFile(t.Context(), e.st, e.owner(t), file(prompt)); err != nil {
			t.Fatal(err)
		}
	}
	ps := e.list(t, e.human, url.Values{}).Items
	if len(ps) != 1 {
		t.Fatalf("problems = %d", len(ps))
	}
	if got := e.refs(t, ps[0].ID); !slices.Equal(got, []string{"1:" + id, "2:" + id}) {
		t.Errorf("seeded refs = %v", got)
	}
}
