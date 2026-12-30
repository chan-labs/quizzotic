// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"bytes"
	"image"
	"image/jpeg"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

const pageCSP = "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'"

// rotatedJPEG is a 40x20 JPEG whose EXIF orientation shows it as 20x40.
func rotatedJPEG(t *testing.T, orientation byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 40, 20)), nil); err != nil {
		t.Fatal(err)
	}
	exif := []byte{'E', 'x', 'i', 'f', 0, 0, 'M', 'M', 0, '*', 0, 0, 0, 8,
		0, 1, 0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, orientation, 0, 0, 0, 0, 0, 0}
	out := append([]byte{0xFF, 0xD8, 0xFF, 0xE1, 0, byte(len(exif) + 2)}, exif...)
	return append(out, buf.Bytes()[2:]...)
}

func imgTag(id, rest string) string {
	return `<img class="qz-image" src="/api/v1/images/` + id + `/content" ` + rest
}

func wantAll(t *testing.T, what, page string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(page, s) {
			t.Errorf("%s lacks %q:\n%s", what, s, page)
		}
	}
}

// The pages of the real server show uploaded images from the instance's own
// content path, with their displayed size, and nothing from anywhere else. An
// image of the answer is not in the page before answering.
func TestRunWebImagesInPages(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	web := e.webSession(t)
	upload := func(file []byte) string {
		return e.upload(t, e.human, file, http.StatusCreated).ID
	}
	// The bearer user and the web session are different users here.
	mine := func(file []byte) string {
		r := e.send(t, "POST", "/images", "", file, map[string]string{"Content-Type": "application/octet-stream",
			"Cookie": "quizzotic_session=" + web.cookie, "X-CSRF-Token": web.csrf})
		if r.code != http.StatusCreated {
			t.Fatalf("upload = %d (%s)", r.code, r.body)
		}
		return decodeReply[imageBody](t, r).ID
	}
	prompt := mine(testimage.PNG(30, 10, 1))
	turned := mine(rotatedJPEG(t, 6))
	gif := mine(testimage.GIF(3))
	reference := mine(testimage.PNG(31, 11, 2))
	explanation := mine(testimage.PNG(32, 12, 3))
	theirs := upload(testimage.PNG(33, 13, 4))

	body := map[string]any{"type": "open", "status": "live",
		"prompt": "![a chart](image:" + prompt + ")\n\n![a turned block](image:" + turned + ")\n\n![a moving dot](image:" + gif + ")\n\n" +
			"![a distant picture](https://images.example.com/x.png)",
		"explanation": "![the why](image:" + explanation + ")",
		"payload":     map[string]any{"reference_answer": "![the how](image:" + reference + ")"}}
	p := web.liveProblem(t, body)

	code, editor := web.page(t, "/problems/"+p.ID.String())
	if code != http.StatusOK {
		t.Fatalf("editor = %d", code)
	}
	wantAll(t, "editor", editor,
		imgTag(prompt, `alt="a chart" width="30" height="10">`),
		imgTag(turned, `alt="a turned block" width="20" height="40">`),
		`<picture><source media="(prefers-reduced-motion: reduce)" srcset="/api/v1/images/`+gif+`/content?still=true">`,
		`data-still="/api/v1/images/`+gif+`/content?still=true"`,
		`<a href="https://images.example.com/x.png">a distant picture</a>`,
		imgTag(explanation, `alt="the why" width="32" height="12">`),
		imgTag(reference, `alt="the how" width="31" height="11">`),
		`data-image-url="/api/v1/images"`, `data-image-max="`,
		`<div class="image-upload" data-for="prompt" hidden>`,
		`<div class="image-upload" data-for="reference_answer" hidden>`,
		`<div class="image-upload" data-for="explanation" hidden>`,
		"/static/image-upload.js?v=", "/static/images.js?v=")

	code, loc, out := web.formPost(t, "/review/start", url.Values{})
	if code != http.StatusSeeOther {
		t.Fatalf("start = %d (%s)", code, out)
	}
	resp := e.do(t, "GET", loc, nil, web.cookie)
	if got := resp.header.Get("Content-Security-Policy"); got != pageCSP {
		t.Errorf("CSP = %q", got)
	}
	card := string(resp.body)
	wantAll(t, "review prompt", card, imgTag(prompt, `alt="a chart" width="30" height="10">`), "/static/images.js?v=")
	for _, hidden := range []string{reference, explanation, "the why", "the how"} {
		if strings.Contains(card, hidden) {
			t.Errorf("the prompt page holds %q of the answer", hidden)
		}
	}
	if strings.Contains(card, `src="https:`) {
		t.Errorf("an external image is loaded:\n%s", card)
	}

	code, result, out := web.formPost(t, loc+"/answer", url.Values{
		"problem_id": {p.ID.String()}, "problem_version": {"1"}, "text": {"x"}})
	if code != http.StatusSeeOther {
		t.Fatalf("answer = %d (%s)", code, out)
	}
	_, shown := web.page(t, result)
	wantAll(t, "result", shown, imgTag(prompt, `alt="a chart"`),
		imgTag(explanation, `alt="the why" width="32" height="12">`),
		imgTag(reference, `alt="the how" width="31" height="11">`))

	// The live preview, and another user's image in it: no size is told.
	code, _, preview := web.formPost(t, "/problems/preview", url.Values{"type": {"open"},
		"prompt": {"![c](image:" + prompt + ") ![theirs](image:" + theirs + ")"}})
	if code != http.StatusOK {
		t.Fatalf("preview = %d (%s)", code, preview)
	}
	wantAll(t, "preview", preview, imgTag(prompt, `alt="c" width="30" height="10">`), imgTag(theirs, `alt="theirs">`))

	_, settings := web.page(t, "/settings")
	wantAll(t, "settings", settings, "Image storage", " of 500 MiB used.")
}

// Settings shows what the user's images take; with no bucket the editor has no
// upload control, and Settings says nothing unless something is stored.
func TestRunWebImagesStorageAndNoBucket(t *testing.T) {
	first := newImgEnv(t, imgSetup{tweak: func(c *config.Images) { c.QuotaBytes = 3 << 20 }})
	web := first.webSession(t)
	_, page := web.page(t, "/settings")
	wantAll(t, "empty settings", page, "0 bytes of 3 MiB used.")
	file := testimage.PNG(100, 100, 1)
	r := first.send(t, "POST", "/images", "", file, map[string]string{"Content-Type": "image/png",
		"Cookie": "quizzotic_session=" + web.cookie, "X-CSRF-Token": web.csrf})
	if r.code != http.StatusCreated {
		t.Fatalf("upload = %d (%s)", r.code, r.body)
	}
	_, page = web.page(t, "/settings")
	wantAll(t, "settings", page, "29.5 KiB of 3 MiB used.")

	for _, stored := range []bool{false, true} {
		var e *imgEnv
		if stored {
			// The bucket setting removed later.
			dir := t.TempDir()
			before := newImgEnv(t, imgSetup{db: dir + "/q.db"})
			w := before.webSession(t)
			before.send(t, "POST", "/images", "", file, map[string]string{"Content-Type": "image/png",
				"Cookie": "quizzotic_session=" + w.cookie, "X-CSRF-Token": w.csrf})
			before.stop()
			e = newImgEnv(t, imgSetup{db: dir + "/q.db", noBucket: true, idp: before.idp})
		} else {
			e = newImgEnv(t, imgSetup{noBucket: true})
		}
		web := e.webSession(t)
		code, editor := web.page(t, "/problems/new")
		if code != http.StatusOK || strings.Contains(editor, "image-upload") || strings.Contains(editor, `type="file"`) ||
			strings.Contains(editor, "data-image-url") {
			t.Errorf("editor with no bucket = %d:\n%s", code, editor)
		}
		_, page := web.page(t, "/settings")
		if got := strings.Contains(page, "Image upload is not configured on this server."); got != stored {
			t.Errorf("stored %v: settings mention storage = %v:\n%s", stored, got, page)
		}
	}
}
