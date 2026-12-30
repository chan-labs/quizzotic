// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/seed"
	"github.com/chan-labs/quizzotic/internal/server"
	"github.com/chan-labs/quizzotic/internal/testsupport/fakebucket"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

const artPack = "builtin:art-architecture"

// seeded runs the server with storage.seed. Seeding needs a user, so the
// first server only makes one.
type seeded struct {
	db   string
	idp  *fakeIDP
	fake *fakebucket.Fake
}

func newSeeded(t *testing.T) seeded {
	t.Helper()
	s := seeded{db: filepath.Join(t.TempDir(), "q.db"), idp: newFakeIDP(t), fake: fakebucket.Start(t)}
	e := s.start(t, imgSetup{})
	e.req(t, "GET", "/problems", e.human, nil, nil)
	e.stop()
	return s
}

// start runs the server again on the same data.
func (s seeded) start(t *testing.T, set imgSetup, specs ...string) *imgEnv {
	t.Helper()
	set.db, set.idp, set.fake = s.db, s.idp, s.fake
	extra := set.cfg
	set.cfg = func(c *config.Config) {
		c.Storage.Seed = specs
		if extra != nil {
			extra(c)
		}
	}
	return newImgEnv(t, set)
}

func (e *imgEnv) all(t *testing.T) []problems.View {
	t.Helper()
	p := e.list(t, e.human, url.Values{"limit": {"100"}})
	if p.NextCursor != nil {
		t.Fatal("more than one page")
	}
	return p.Items
}

func (e *imgEnv) imageList(t *testing.T) (items []imageBody, raw string) {
	t.Helper()
	r := e.req(t, "GET", "/images?limit=100", e.human, nil, nil)
	if r.code != http.StatusOK {
		t.Fatalf("list images = %d (%s)", r.code, r.body)
	}
	return decodeReply[struct {
		Items []imageBody `json:"items"`
	}](t, r).Items, string(r.body)
}

var imageDest = regexp.MustCompile(`\]\(image:([^)]*)\)`)

// The pack loads through the server with a bucket: every picture is served, in
// all four formats with one animation, the stored text holds image IDs, no
// file name is kept or returned, and a second start uploads and changes
// nothing.
func TestRunSeedArtPack(t *testing.T) {
	s := newSeeded(t)
	e := s.start(t, imgSetup{}, "builtin:fsrs-basics", artPack)

	items, rawImages := e.imageList(t)
	types := map[string]int{}
	animated := 0
	byID := map[string]imageBody{}
	for _, im := range items {
		byID[im.ID] = im
		types[im.MediaType]++
		c := e.send(t, "GET", "/images/"+im.ID+"/content", e.human, nil, nil)
		if c.code != http.StatusOK || c.header.Get("Content-Type") != im.MediaType || int64(len(c.body)) != im.Bytes {
			t.Errorf("content of %s = %d %s %d bytes, want %+v", im.ID, c.code, c.header.Get("Content-Type"), len(c.body), im)
		}
		if im.Frames > 1 {
			animated++
			still := e.send(t, "GET", "/images/"+im.ID+"/content?still=true", e.human, nil, nil)
			if still.code != http.StatusOK || len(still.body) >= len(c.body) {
				t.Errorf("still = %d, %d bytes of %d", still.code, len(still.body), len(c.body))
			}
		}
	}
	for _, mt := range []string{"image/png", "image/jpeg", "image/webp", "image/gif"} {
		if types[mt] == 0 {
			t.Errorf("no %s image: %v", mt, types)
		}
	}
	if animated != 1 {
		t.Errorf("%d animated images, want 1", animated)
	}

	inPrompt, inExplanation := 0, 0
	used := map[string]bool{}
	byType := map[string]int{}
	art := 0
	leak := regexp.MustCompile(`p[0-9][0-9]\.|art-architecture`)
	for _, p := range e.all(t) {
		full := p.Prompt + p.Explanation + string(p.Payload)
		if !strings.Contains(p.Source, "Picture:") {
			continue
		}
		art++
		byType[p.Type]++
		if p.Status != problems.StatusLive || leak.MatchString(full) {
			t.Errorf("problem %s: status %s, text %q", p.ID, p.Status, full)
		}
		for _, text := range []string{p.Prompt, p.Explanation} {
			for _, m := range imageDest.FindAllStringSubmatch(text, -1) {
				if _, ok := byID[m[1]]; !ok {
					t.Errorf("problem %s references %q, not one of the images", p.ID, m[1])
				}
				used[m[1]] = true
			}
		}
		if imageDest.MatchString(p.Prompt) {
			inPrompt++
		}
		if imageDest.MatchString(p.Explanation) {
			inExplanation++
		}
		view := e.req(t, "GET", "/problems/"+p.ID.String()+"?view=prompt", e.human, nil, nil)
		if view.code != http.StatusOK || strings.Contains(string(view.body), "Picture:") {
			t.Errorf("prompt view = %d (%s)", view.code, view.body)
		}
	}
	if art < 14 || art > 18 || inPrompt == 0 || inExplanation == 0 || len(used) != len(items) ||
		byType["mcq"] == 0 || byType["cloze"] == 0 || byType["open"] == 0 {
		t.Errorf("art problems %d %v, pictures in %d prompts and %d explanations, %d of %d used",
			art, byType, inPrompt, inExplanation, len(used), len(items))
	}
	if leak.MatchString(rawImages) {
		t.Errorf("image list names a file: %s", rawImages)
	}
	objects, puts, _ := s.fake.Counts()
	if objects != len(items) || puts != len(items) {
		t.Errorf("%d objects after %d puts, want %d of each", objects, puts, len(items))
	}
	before := e.all(t)
	e.stop()

	e = s.start(t, imgSetup{}, "builtin:fsrs-basics", artPack)
	if _, again, _ := s.fake.Counts(); again != puts {
		t.Errorf("second start uploaded %d files", again-puts)
	}
	after := e.all(t)
	if len(after) != len(before) {
		t.Fatalf("%d problems after %d", len(after), len(before))
	}
	for i := range after {
		if after[i].ETag() != before[i].ETag() {
			t.Errorf("problem %s changed on the second start", after[i].ID)
		}
	}
	if !strings.Contains(e.logs.String(), `created=0 updated=0`) || strings.Contains(e.logs.String(), "skipped") {
		t.Errorf("log: %s", e.logs.String())
	}
}

// Without a bucket the pack is skipped with a warning, the others apply, and
// it loads on the first start with one.
func TestRunSeedArtPackNeedsBucket(t *testing.T) {
	s := newSeeded(t)
	e := s.start(t, imgSetup{noBucket: true}, artPack, "builtin:fsrs-basics")
	got := e.all(t)
	if len(got) == 0 || slices.ContainsFunc(got, func(p problems.View) bool { return strings.Contains(p.Source, "Picture:") }) {
		t.Errorf("%d problems without a bucket; want only the starter pack", len(got))
	}
	quizzes := e.req(t, "GET", "/quizzes", e.human, nil, nil)
	if strings.Contains(string(quizzes.body), "art and architecture") {
		t.Errorf("part of the skipped pack was applied: %s", quizzes.body)
	}
	if log := e.logs.String(); !strings.Contains(log, "level=WARN") || !strings.Contains(log, "seed pack skipped") ||
		!strings.Contains(log, "not configured") {
		t.Errorf("log: %s", log)
	}
	e.stop()

	e = s.start(t, imgSetup{}, artPack, "builtin:fsrs-basics")
	if items, _ := e.imageList(t); len(items) == 0 || len(e.all(t)) <= len(got) {
		t.Error("the pack did not load once there was a bucket")
	}
}

// writePack makes a seed file with its pictures in a new folder.
func writePack(t *testing.T, yaml string, files map[string][]byte) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	spec := filepath.Join(dir, "pack.yaml")
	if err := os.WriteFile(spec, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	return spec
}

func onePicture(key string) string {
	return `
version: 1
problems:
  - key: ` + key + `
    type: open
    prompt: "![a square](image:pics/a.png) What?"
    payload: {reference_answer: "![a square](image:pics/a.png)"}
`
}

// A bucket that fails, or does not answer, is given up on at once: the other
// packs with pictures are skipped without asking it again, and packs without
// pictures apply.
func TestRunSeedGivesUpOnBucket(t *testing.T) {
	for name, hang := range map[string]bool{"refuses": false, "hangs": true} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			release := make(chan struct{})
			s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				if hang {
					select {
					case <-release:
					case <-r.Context().Done():
					}
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			t.Cleanup(s3.Close)
			t.Cleanup(func() { close(release) })

			one := writePack(t, onePicture("one"), map[string][]byte{"pics/a.png": testimage.PNG(4, 4, 1)})
			two := writePack(t, onePicture("two"), map[string][]byte{"pics/a.png": testimage.PNG(4, 4, 2)})
			set := imgSetup{tweak: func(c *config.Images) { c.Endpoint = s3.URL }}
			set.opts.SeedImageTimeout = 500 * time.Millisecond
			if !hang {
				set.opts.SeedImageTimeout = 0
			}
			began := time.Now()
			e := newSeeded(t).start(t, set, one, artPack, two, "builtin:fsrs-basics")
			if took := time.Since(began); took > 20*time.Second {
				t.Errorf("start took %s", took)
			}
			if n := calls.Load(); n != 1 {
				t.Errorf("the bucket was asked %d times, want once", n)
			}
			if n := strings.Count(e.logs.String(), "seed pack skipped"); n != 3 {
				t.Errorf("%d packs skipped, want 3: %s", n, e.logs.String())
			}
			if len(e.all(t)) == 0 {
				t.Error("the pack without pictures was not applied")
			}
		})
	}
}

// A refusal that is not the bucket's, the quota here, skips the pack it
// concerns and no other.
func TestRunSeedQuotaSkipsOnePack(t *testing.T) {
	small, big := testimage.PNG(4, 4, 1), testimage.PNG(64, 64, 2)
	bigPack := writePack(t, onePicture("big"), map[string][]byte{"pics/a.png": big})
	smallPack := writePack(t, onePicture("small"), map[string][]byte{"pics/a.png": small})
	e := newSeeded(t).start(t, imgSetup{tweak: func(c *config.Images) { c.QuotaBytes = 2000 }}, bigPack, smallPack)
	if got := e.all(t); len(got) != 1 || !strings.Contains(e.logs.String(), "quota") {
		t.Errorf("%d problems, log: %s", len(got), e.logs.String())
	}
}

// Only new and changed problems upload; a changed picture makes a new version,
// and a deleted problem uploads nothing.
func TestRunSeedUploadsChangesOnly(t *testing.T) {
	s := newSeeded(t)
	yaml := onePicture("one") + `
  - key: two
    type: open
    prompt: "![another](image:pics/b.png) Which?"
    payload: {reference_answer: x}
`
	spec := writePack(t, yaml, map[string][]byte{"pics/a.png": testimage.PNG(4, 4, 1), "pics/b.png": testimage.PNG(4, 4, 2)})
	rewrite := func(name string, data []byte) {
		if err := os.WriteFile(filepath.Join(filepath.Dir(spec), name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	puts := func() int { _, n, _ := s.fake.Counts(); return n }

	e := s.start(t, imgSetup{}, spec)
	first := e.all(t)
	if len(first) != 2 || puts() != 2 {
		t.Fatalf("%d problems, %d puts", len(first), puts())
	}
	var one, two problems.View
	for _, p := range first {
		if strings.Contains(p.Prompt, "What?") {
			one = p
		} else {
			two = p
		}
	}
	ref := imageDest.FindStringSubmatch(one.Prompt)[1]
	var payload problems.OpenPayload
	if err := json.Unmarshal(one.Payload, &payload); err != nil || payload.ReferenceAnswer != "![a square](image:"+ref+")" {
		t.Errorf("reference answer = %q (%v)", payload.ReferenceAnswer, err)
	}
	etag := e.req(t, "GET", "/problems/"+two.ID.String(), e.human, nil, nil).header.Get("ETag")
	if r := e.req(t, "DELETE", "/problems/"+two.ID.String(), e.human, nil, map[string]string{"If-Match": etag}); r.code != http.StatusNoContent {
		t.Fatalf("delete = %d (%s)", r.code, r.body)
	}
	e.stop()

	rewrite("pics/a.png", testimage.PNG(4, 4, 3))
	rewrite("pics/b.png", testimage.PNG(4, 4, 4))
	e = s.start(t, imgSetup{}, spec)
	got := e.all(t)
	if len(got) != 1 || got[0].Version != 2 || imageDest.FindStringSubmatch(got[0].Prompt)[1] == ref || puts() != 3 {
		t.Errorf("after changing both pictures: %+v, %d puts", got, puts())
	}
}

// A missing or refused picture, or a picture without alt text, stops the start,
// bucket or not.
func TestRunSeedInvalidPictureStopsStart(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, testimage.PNG(4, 4, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		dest, link, want string
	}{
		"missing":        {dest: "gone.png", want: "gone.png"},
		"parent":         {dest: "../secret.png", want: "escapes"},
		"absolute":       {dest: outside, want: "escapes"},
		"symlink out":    {dest: "l.png", link: outside, want: "l.png"},
		"a folder":       {dest: ".", want: "not a regular file"},
		"built-in style": {dest: "art-architecture/p01.jpg", want: "p01.jpg"},
	} {
		t.Run(name, func(t *testing.T) {
			spec := writePack(t, strings.ReplaceAll(onePicture("one"), "pics/a.png", tc.dest), nil)
			if tc.link != "" {
				if err := os.Symlink(tc.link, filepath.Join(filepath.Dir(spec), "l.png")); err != nil {
					t.Skip(err)
				}
			}
			if _, err := seed.Load(spec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("load = %v, want it to say %q", err, tc.want)
			}
		})
	}
	// Through the server.
	spec := writePack(t, onePicture("one"), nil)
	wantRunError(t, spec, `image file "pics/a.png"`)
}

// The stored digest of a problem without pictures is what it was before seed
// files could name any: the hash of the problem alone.
func TestRunSeedDigestsWithoutPictures(t *testing.T) {
	s := newSeeded(t)
	e := s.start(t, imgSetup{noBucket: true}, "builtin:fsrs-basics")
	f, err := seed.Load("builtin:fsrs-basics")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range f.Problems {
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		entry, err := e.st.SeedKeys().Get(t.Context(), e.owner(t), seed.KindProblem, p.Key)
		if err != nil || entry.Digest != hex.EncodeToString(sum[:]) {
			t.Errorf("%s: digest %q (%v)", p.Key, entry.Digest, err)
		}
	}
}

// wantRunError starts a server whose storage.seed is spec and checks that it
// refuses to.
func wantRunError(t *testing.T, spec, want string) {
	t.Helper()
	cfg := config.Default()
	cfg.Server.PublicURL = "https://quizzotic.example.com"
	cfg.Storage.URL = "sqlite://" + filepath.Join(t.TempDir(), "q.db")
	cfg.Storage.Seed = []string{spec}
	cfg.Auth.Issuers = []config.Issuer{{Name: "test", Issuer: newFakeIDP(t).srv.URL, Audiences: []string{itAudience},
		Scopes:  []string{"openid"},
		Clients: []config.Client{{ID: "quizzotic-cli", Kind: "human"}}}}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	err = server.Run(ctx, &cfg, slog.New(slog.DiscardHandler), server.Options{Listener: ln})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("server.Run = %v, want an error about %s", err, want)
	}
}
