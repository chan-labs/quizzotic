// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/server"
	"github.com/chan-labs/quizzotic/internal/testsupport/fakebucket"
	"github.com/chan-labs/quizzotic/internal/testsupport/ownerscope"
	"github.com/chan-labs/quizzotic/internal/testsupport/serverrun"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

// fakeImageOptions is a bucket-backed configuration for newITEnv.
func fakeImageOptions(t *testing.T) images.Options {
	t.Helper()
	b, err := bucket.New(fakebucket.Start(t).Options())
	if err != nil {
		t.Fatal(err)
	}
	return images.Options{Bucket: b, MaxBytes: 5 << 20, QuotaBytes: 500 << 20}
}

func init() {
	ownerScope.Exempt("POST /images",
		"creates a row owned by the caller; a hash match is only ever against the caller's own images")
	ownerScope.Resource(ownerscope.Resource{
		Name: "images",
		Create: func(t testing.TB, c *ownerscope.Client) ownerscope.Created {
			t.Helper()
			file := testimage.PNG(4, 4, uint64(time.Now().UnixNano()))
			r := c.Do("POST", "/images", map[string]any{"data": base64.StdEncoding.EncodeToString(file)})
			if r.Code != http.StatusCreated {
				t.Fatalf("upload = %d (%s)", r.Code, r.Body)
			}
			var img imageBody
			if err := json.Unmarshal(r.Body, &img); err != nil {
				t.Fatal(err)
			}
			return ownerscope.Created{
				Params:  ownerscope.Params{"id": img.ID},
				Secrets: []string{string(file), `"width":4`},
			}
		},
		Ops: []ownerscope.Op{
			{Pattern: "GET /images", List: true},
			{Pattern: "GET /images/{id}"},
			{Pattern: "GET /images/{id}/content"},
		},
	})
}

type imageBody struct {
	ID        string `json:"id"`
	MediaType string `json:"media_type"`
	Bytes     int64  `json:"bytes"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Frames    int    `json:"frames"`
}

// imgEnv is server.Run with a real config, a fake IdP and a fake bucket.
type imgEnv struct {
	*probEnv
	fake *fakebucket.Fake
	logs *syncBuffer
	stop func()
	db   string
}

type imgSetup struct {
	db    string // reuse a database; default: a new one
	idp   *fakeIDP
	fake  *fakebucket.Fake // nil with noBucket
	tweak func(*config.Images)
	opts  server.Options
	// noBucket starts the server without images.bucket.
	noBucket bool
	// cfg changes the rest of the config.
	cfg func(*config.Config)
}

func newImgEnv(t *testing.T, s imgSetup) *imgEnv {
	t.Helper()
	if s.db == "" {
		s.db = filepath.Join(t.TempDir(), "q.db")
	}
	if s.idp == nil {
		s.idp = newFakeIDP(t)
	}
	if s.fake == nil {
		s.fake = fakebucket.Start(t)
	}
	cfg := config.Default()
	cfg.Server.PublicURL = "https://quizzotic.example.com"
	cfg.Storage.URL = "sqlite://" + s.db
	cfg.Auth.Issuers = []config.Issuer{{
		Name: "test", Issuer: s.idp.srv.URL, Audiences: []string{itAudience},
		Scopes: []string{"openid", "profile", "email"},
		Clients: []config.Client{
			{ID: itWebClient, Kind: "human", Secret: itWebSecret},
			{ID: "quizzotic-cli", Kind: "human"},
			{ID: "quizzotic-agent", Kind: "agent", AllowedScopes: []string{"problems:read", "problems:write"}},
		},
	}}
	if !s.noBucket {
		o := s.fake.Options()
		cfg.Images.Bucket, cfg.Images.Endpoint, cfg.Images.Region = o.Bucket, o.Endpoint, o.Region
		cfg.Images.AccessKeyID, cfg.Images.SecretAccessKey = config.Secret(o.AccessKeyID), config.Secret(o.SecretAccessKey)
	}
	if s.tweak != nil {
		s.tweak(&cfg.Images)
	}
	if s.cfg != nil {
		s.cfg(&cfg)
	}
	logs := &syncBuffer{}
	srv := serverrun.StartLogging(t, &cfg, s.opts, slog.New(slog.NewTextHandler(logs, nil)))
	e := newRunClientEnv(t, s.idp, srv.URL, s.db)
	return &imgEnv{probEnv: e, fake: s.fake, logs: logs, stop: srv.Stop, db: s.db}
}

// send makes one request; body may be nil, []byte or an io.Reader.
func (e *imgEnv) send(t *testing.T, method, path, tok string, body any, hdr map[string]string) reply {
	t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case io.Reader:
		rd = b
	}
	req, err := http.NewRequest(method, e.srv.URL+"/api/v1"+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("%s %s: reading: %v", method, path, err)
	}
	return reply{resp.StatusCode, resp.Header, b}
}

func (e *imgEnv) upload(t *testing.T, tok string, file []byte, want int, hdr ...string) imageBody {
	t.Helper()
	h := map[string]string{"Content-Type": "image/png"}
	for i := 0; i+1 < len(hdr); i += 2 {
		h[hdr[i]] = hdr[i+1]
	}
	r := e.send(t, "POST", "/images", tok, file, h)
	if r.code != want {
		t.Fatalf("upload = %d, want %d (%s)", r.code, want, r.body)
	}
	img := decodeReply[imageBody](t, r)
	if got := r.header.Get("Location"); got != "/api/v1/images/"+img.ID {
		t.Errorf("Location = %q", got)
	}
	return img
}

func (e *imgEnv) uploadJSON(t *testing.T, tok string, file []byte, hdr ...string) reply {
	t.Helper()
	body, err := json.Marshal(map[string]string{"data": base64.StdEncoding.EncodeToString(file)})
	if err != nil {
		t.Fatal(err)
	}
	h := map[string]string{"Content-Type": "application/json"}
	for i := 0; i+1 < len(hdr); i += 2 {
		h[hdr[i]] = hdr[i+1]
	}
	return e.send(t, "POST", "/images", tok, body, h)
}

func (e *imgEnv) stored(t *testing.T) int {
	t.Helper()
	var page struct {
		Items []imageBody `json:"items"`
	}
	r := e.send(t, "GET", "/images", e.human, nil, nil)
	if err := json.Unmarshal(r.body, &page); err != nil || r.code != http.StatusOK {
		t.Fatalf("list = %d %s", r.code, r.body)
	}
	return len(page.Items)
}

func (e *imgEnv) key(t *testing.T, id string) string {
	t.Helper()
	uid, _ := e.userFor(t, "author-sub")
	return uid + "/" + id
}

// A 5 MB file goes up and comes back byte for byte over real connections,
// with the headers the spec names, conditional requests and repeat uploads.
func TestRunImagesRoundTrip(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	file := testimage.PNG(1300, 1300, 1)
	if n := len(file); n < 5_000_000 || n > 5<<20 {
		t.Fatalf("test file is %d bytes, want just under 5 MiB", n)
	}
	img := e.upload(t, e.human, file, http.StatusCreated)
	if img.MediaType != "image/png" || img.Width != 1300 || img.Height != 1300 || img.Frames != 1 || img.Bytes != int64(len(file)) {
		t.Fatalf("image = %+v", img)
	}
	if got, ok := e.fake.Object(e.key(t, img.ID)); !ok || !bytes.Equal(got, file) {
		t.Fatalf("object under <owner>/<image>: found %v, %d bytes", ok, len(got))
	}
	if got := decodeReply[imageBody](t, e.send(t, "GET", "/images/"+img.ID, e.human, nil, nil)); got != img {
		t.Errorf("get = %+v, want %+v", got, img)
	}

	r := e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, nil)
	if r.code != http.StatusOK || !bytes.Equal(r.body, file) {
		t.Fatalf("content = %d, %d bytes", r.code, len(r.body))
	}
	etag := r.header.Get("ETag")
	for name, want := range map[string]string{
		"Content-Type":                 "image/png",
		"Content-Length":               strconv.Itoa(len(file)),
		"X-Content-Type-Options":       "nosniff",
		"Content-Security-Policy":      "default-src 'none'; sandbox",
		"Cross-Origin-Resource-Policy": "same-origin",
		"Cache-Control":                "private, no-cache",
	} {
		if got := r.header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if len(etag) < 10 || r.header.Get("Content-Disposition") != "" {
		t.Errorf("headers = %v", r.header)
	}

	_, _, gets := e.fake.Counts()
	for _, v := range []string{etag, "W/" + etag, `"other", ` + etag, "*"} {
		nm := e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, map[string]string{"If-None-Match": v})
		if nm.code != http.StatusNotModified || len(nm.body) != 0 || nm.header.Get("ETag") != etag ||
			nm.header.Get("Cache-Control") != "private, no-cache" {
			t.Errorf("If-None-Match %s = %d %v", v, nm.code, nm.header)
		}
	}
	if _, _, after := e.fake.Counts(); after != gets {
		t.Errorf("a 304 downloaded the file (%d requests)", after-gets)
	}
	// The owner check comes before the 304, and another user gets 404.
	other := e.idp.access("quizzotic-cli", "other-sub", with("name", "Other"), with("email", "other@example.com"))
	for _, path := range []string{"/images/" + img.ID, "/images/" + img.ID + "/content", "/images/" + img.ID + "/content?still=true"} {
		e.send(t, "GET", path, other, nil, map[string]string{"If-None-Match": etag}).wantProblem(t, http.StatusNotFound, "not-found")
		e.send(t, "GET", path, "", nil, map[string]string{"If-None-Match": etag}).wantProblem(t, http.StatusUnauthorized, "unauthorized")
	}
	e.send(t, "GET", "/images/not-an-id/content", e.human, nil, nil).wantProblem(t, http.StatusNotFound, "not-found")

	// A repeat upload, here over JSON-less raw bytes with no content type,
	// returns the same image and restores a lost file.
	e.fake.Remove(e.key(t, img.ID))
	e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, nil).wantProblem(t, http.StatusNotFound, "not-found")
	if logs := e.logs.String(); !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, "file missing from the bucket") {
		t.Errorf("a missing file was not logged as an error:\n%s", logs)
	}
	if again := e.upload(t, e.human, file, http.StatusOK, "Content-Type", ""); again != img {
		t.Errorf("repeat upload = %+v, want %+v", again, img)
	}
	if r := e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, nil); !bytes.Equal(r.body, file) {
		t.Errorf("content after restoring = %d", r.code)
	}
	if n := e.stored(t); n != 1 {
		t.Errorf("images = %d, want 1", n)
	}
	// The same bytes from another user are that user's own image.
	if theirs := e.upload(t, other, file, http.StatusCreated); theirs.ID == img.ID {
		t.Error("another user got the owner's image")
	}

	// A download that breaks part way is not a complete response.
	e.fake.SetTruncate(true)
	req, err := http.NewRequest(http.MethodGet, e.srv.URL+"/api/v1/images/"+img.ID+"/content", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.human)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || err == nil || len(got) >= len(file) {
		t.Errorf("cut off download = %d, %d bytes, err %v; want a read error", resp.StatusCode, len(got), err)
	}
}

// Far over the default limit, with and without a declared length, the client
// still receives the 413 while it is sending.
func TestRunImagesVeryLargeUpload(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	huge := testimage.PNG(2600, 2600, 1) // about 20 MB
	raw := map[string]string{"Content-Type": "image/png"}
	for range 3 {
		e.send(t, "POST", "/images", e.human, huge, raw).wantProblem(t, http.StatusRequestEntityTooLarge, "payload-too-large")
		e.send(t, "POST", "/images", e.human, io.MultiReader(bytes.NewReader(huge)), raw).
			wantProblem(t, http.StatusRequestEntityTooLarge, "payload-too-large")
	}
}

// The JSON form, agents, idempotency keys, and the 1 MiB limit everywhere the
// raw form is not.
func TestRunImagesBodyFormsAndIdempotency(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	small := testimage.PNG(10, 10, 1)
	big := testimage.PNG(700, 700, 2)  // about 1.5 MB
	big2 := testimage.PNG(700, 700, 3) // the same size, other pixels

	r := e.uploadJSON(t, e.agent, small)
	if r.code != http.StatusCreated {
		t.Fatalf("JSON upload = %d (%s)", r.code, r.body)
	}
	img := decodeReply[imageBody](t, r)
	if got := e.send(t, "GET", "/images/"+img.ID+"/content", e.agent, nil, nil); !bytes.Equal(got.body, small) {
		t.Errorf("content = %d", got.code)
	}
	e.uploadJSON(t, e.human, big).wantProblem(t, http.StatusRequestEntityTooLarge, "payload-too-large")
	e.uploadJSON(t, e.human, big, "Idempotency-Key", "j").wantProblem(t, http.StatusRequestEntityTooLarge, "payload-too-large")
	for _, body := range []string{`{}`, `{"data":""}`, `{"data":"!!"}`} {
		e.send(t, "POST", "/images", e.human, []byte(body), map[string]string{"Content-Type": "application/json"}).
			wantProblem(t, http.StatusUnprocessableEntity, "validation")
	}
	e.send(t, "POST", "/images", e.human, []byte(`{"data":"AAAA","filename":"x.png"}`),
		map[string]string{"Content-Type": "application/json; charset=utf-8"}).wantProblem(t, http.StatusBadRequest, "bad-request")

	// Every other route keeps the limit, with and without a key.
	huge := []byte(`{"type":"open","prompt":"` + strings.Repeat("a", 2<<20) + `"}`)
	for _, hdr := range []map[string]string{
		{"Content-Type": "application/json"},
		{"Content-Type": "application/json", "Idempotency-Key": "p"},
		{"Content-Type": "image/png", "Idempotency-Key": "p2"},
	} {
		if got := e.send(t, "POST", "/problems", e.human, huge, hdr); got.code != http.StatusRequestEntityTooLarge {
			t.Errorf("large POST /problems %v = %d", hdr, got.code)
		}
	}

	first := e.upload(t, e.human, big, http.StatusCreated, "Idempotency-Key", "k")
	_, puts, _ := e.fake.Counts()
	replay := e.send(t, "POST", "/images", e.human, big, map[string]string{"Content-Type": "image/png", "Idempotency-Key": "k"})
	if replay.code != http.StatusCreated || replay.header.Get("Idempotency-Replayed") != "true" ||
		decodeReply[imageBody](t, replay) != first {
		t.Fatalf("replay = %d %v %s", replay.code, replay.header, replay.body)
	}
	if _, after, _ := e.fake.Counts(); after != puts {
		t.Error("a replay wrote to the bucket")
	}
	e.send(t, "POST", "/images", e.human, big2, map[string]string{"Content-Type": "image/png", "Idempotency-Key": "k"}).
		wantProblem(t, http.StatusUnprocessableEntity, "idempotency-key-reuse")

	uid, _ := e.userFor(t, "author-sub")
	owner, err := domain.ParseID(uid)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := e.st.Idempotency().Get(t.Context(), owner, "k", time.Now())
	if err != nil || len(rec.Body) > 1024 {
		t.Errorf("stored record: %d bytes, %v; it must not hold the image", len(rec.Body), err)
	}
}

func TestRunImagesRefusals(t *testing.T) {
	file := testimage.PNG(40, 40, 1)
	size := int64(len(file))
	e := newImgEnv(t, imgSetup{tweak: func(c *config.Images) { c.MaxBytes, c.QuotaBytes = 2*size, 2*size+size/2 }})
	large := testimage.PNG(80, 80, 1)

	raw := map[string]string{"Content-Type": "image/png"}
	e.send(t, "POST", "/images", e.human, large, raw).wantProblem(t, http.StatusRequestEntityTooLarge, "payload-too-large")
	// The same without a declared length, and as JSON.
	e.send(t, "POST", "/images", e.human, io.MultiReader(bytes.NewReader(large)), raw).
		wantProblem(t, http.StatusRequestEntityTooLarge, "payload-too-large")
	e.uploadJSON(t, e.human, large).wantProblem(t, http.StatusRequestEntityTooLarge, "payload-too-large")

	e.send(t, "POST", "/images", e.human, []byte("<svg/>"), raw).wantProblem(t, http.StatusUnsupportedMediaType, "unsupported-media-type")
	e.send(t, "POST", "/images", e.human, []byte(nil), raw).wantProblem(t, http.StatusUnsupportedMediaType, "unsupported-media-type")
	e.send(t, "POST", "/images", e.human, file[:len(file)-20], raw).wantProblem(t, http.StatusUnprocessableEntity, "validation")
	if n, puts, _ := e.fake.Counts(); n != 0 || puts != 0 || e.stored(t) != 0 {
		t.Fatalf("refused uploads left %d objects, %d writes, %d rows", n, puts, e.stored(t))
	}

	e.upload(t, e.human, file, http.StatusCreated)
	e.upload(t, e.human, testimage.PNG(40, 40, 2), http.StatusCreated)
	third := testimage.PNG(40, 40, 3)
	e.send(t, "POST", "/images", e.human, third, raw).wantProblem(t, http.StatusConflict, "quota-exceeded")
	e.uploadJSON(t, e.human, third).wantProblem(t, http.StatusConflict, "quota-exceeded")
	// A repeat is not counted again, and another user has a quota of their own.
	e.upload(t, e.human, file, http.StatusOK)
	other := e.idp.access("quizzotic-cli", "other-sub", with("name", "Other"), with("email", "other@example.com"))
	e.upload(t, other, third, http.StatusCreated)
}

func TestRunImagesParallelUploadsStayInQuota(t *testing.T) {
	size := int64(len(testimage.PNG(64, 64, 0)))
	e := newImgEnv(t, imgSetup{tweak: func(c *config.Images) { c.QuotaBytes = 3 * size }})
	e.stored(t) // provision the user
	var wg sync.WaitGroup
	codes := make([]int, 10)
	for i := range codes {
		file := testimage.PNG(64, 64, uint64(i+1))
		wg.Go(func() {
			req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/images", bytes.NewReader(file))
			if err != nil {
				return
			}
			req.Header.Set("Authorization", "Bearer "+e.human)
			req.Header.Set("Content-Type", "image/png")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			_ = resp.Body.Close()
			codes[i] = resp.StatusCode
		})
	}
	wg.Wait()
	slices.Sort(codes)
	want := []int{201, 201, 201, 409, 409, 409, 409, 409, 409, 409}
	if !slices.Equal(codes, want) || e.stored(t) != 3 {
		t.Fatalf("codes = %v, %d stored", codes, e.stored(t))
	}
}

func TestRunImagesBucketDown(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	file := testimage.PNG(10, 10, 1)
	img := e.upload(t, e.human, file, http.StatusCreated)
	later := testimage.PNG(10, 10, 2)

	e.fake.SetDown(true)
	raw := map[string]string{"Content-Type": "image/png", "Idempotency-Key": "retry"}
	e.send(t, "POST", "/images", e.human, later, raw).wantProblem(t, http.StatusServiceUnavailable, "unavailable")
	e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, nil).wantProblem(t, http.StatusServiceUnavailable, "unavailable")
	// The failed upload's image is pending: not visible yet.
	if n := e.stored(t); n != 1 {
		t.Errorf("visible images = %d, want 1", n)
	}
	if logs := e.logs.String(); strings.Contains(logs, "test-secret-access-key") || strings.Contains(logs, "test-access-key-id") {
		t.Error("a bucket key was logged")
	}

	// A retry, with the same key, finishes the pending row.
	e.fake.SetDown(false)
	r := e.send(t, "POST", "/images", e.human, later, raw)
	if r.code != http.StatusOK {
		t.Fatalf("retry = %d (%s)", r.code, r.body)
	}
	done := decodeReply[imageBody](t, r)
	if got := e.send(t, "GET", "/images/"+done.ID+"/content", e.human, nil, nil); !bytes.Equal(got.body, later) {
		t.Errorf("content after retry = %d", got.code)
	}
}

func TestRunImagesNoBucket(t *testing.T) {
	db, idp := filepath.Join(t.TempDir(), "q.db"), newFakeIDP(t)
	with1 := newImgEnv(t, imgSetup{db: db, idp: idp})
	img := with1.upload(t, with1.human, testimage.PNG(10, 10, 1), http.StatusCreated)
	with1.stop()

	// The setting removed: rows stay, upload and content answer 501.
	e := newImgEnv(t, imgSetup{db: db, idp: idp, noBucket: true})
	for _, file := range [][]byte{testimage.PNG(10, 10, 2), testimage.PNG(700, 700, 2)} {
		for _, key := range []string{"", "k"} {
			e.send(t, "POST", "/images", e.human, file, map[string]string{"Content-Type": "image/png", "Idempotency-Key": key}).
				wantProblem(t, http.StatusNotImplemented, "not-implemented")
		}
	}
	e.uploadJSON(t, e.human, testimage.PNG(10, 10, 3)).wantProblem(t, http.StatusNotImplemented, "not-implemented")
	e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, nil).wantProblem(t, http.StatusNotImplemented, "not-implemented")
	e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, map[string]string{"If-None-Match": "*"}).
		wantProblem(t, http.StatusNotImplemented, "not-implemented")
	other := idp.access("quizzotic-cli", "other-sub", with("name", "Other"), with("email", "other@example.com"))
	e.send(t, "GET", "/images/"+img.ID+"/content", other, nil, nil).wantProblem(t, http.StatusNotFound, "not-found")
	if r := e.send(t, "GET", "/images/"+img.ID, e.human, nil, nil); r.code != http.StatusOK || e.stored(t) != 1 {
		t.Errorf("metadata without a bucket = %d", r.code)
	}
}

func TestRunImagesGIFStill(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	img := e.upload(t, e.human, testimage.GIF(3), http.StatusCreated)
	if img.MediaType != "image/gif" || img.Frames != 3 {
		t.Fatalf("image = %+v", img)
	}
	moving := e.send(t, "GET", "/images/"+img.ID+"/content", e.human, nil, nil)
	still := e.send(t, "GET", "/images/"+img.ID+"/content?still=true", e.human, nil, nil)
	if still.code != http.StatusOK || len(still.body) >= len(moving.body) || still.header.Get("ETag") == moving.header.Get("ETag") ||
		still.header.Get("Content-Type") != "image/gif" || still.header.Get("Content-Length") != strconv.Itoa(len(still.body)) {
		t.Fatalf("still = %d, %d of %d bytes, %v", still.code, len(still.body), len(moving.body), still.header)
	}
	nm := e.send(t, "GET", "/images/"+img.ID+"/content?still=true", e.human, nil,
		map[string]string{"If-None-Match": still.header.Get("ETag")})
	if nm.code != http.StatusNotModified {
		t.Errorf("still revalidation = %d", nm.code)
	}
	e.send(t, "GET", "/images/"+img.ID+"/content?still=maybe", e.human, nil, nil).wantProblem(t, http.StatusUnprocessableEntity, "validation")

	// Ignored for other images.
	png := e.upload(t, e.human, testimage.PNG(10, 10, 1), http.StatusCreated)
	a := e.send(t, "GET", "/images/"+png.ID+"/content", e.human, nil, nil)
	b := e.send(t, "GET", "/images/"+png.ID+"/content?still=true", e.human, nil, nil)
	if !bytes.Equal(a.body, b.body) || a.header.Get("ETag") != b.header.Get("ETag") {
		t.Error("still changed a PNG")
	}
}

// The web session cookie keeps its CSRF protection on uploads.
func TestRunImagesWebSessionCSRF(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	web := e.webSession(t)
	file := testimage.PNG(700, 700, 1)
	cookie := func(csrf string) map[string]string {
		h := map[string]string{"Content-Type": "image/png", "Cookie": "quizzotic_session=" + web.cookie}
		if csrf != "" {
			h["X-CSRF-Token"] = csrf
		}
		return h
	}
	for _, token := range []string{"", "wrong"} {
		e.send(t, "POST", "/images", "", file, cookie(token)).wantProblem(t, http.StatusForbidden, "forbidden")
	}
	if n, puts, _ := e.fake.Counts(); n != 0 || puts != 0 {
		t.Fatalf("refused upload reached the bucket")
	}
	r := e.send(t, "POST", "/images", "", file, cookie(web.csrf))
	if r.code != http.StatusCreated {
		t.Fatalf("upload with CSRF = %d (%s)", r.code, r.body)
	}
	img := decodeReply[imageBody](t, r)
	if got := e.send(t, "GET", "/images/"+img.ID+"/content", "", nil, cookie("")); !bytes.Equal(got.body, file) {
		t.Errorf("content with the cookie = %d", got.code)
	}
}

// slowReader hands out data in pieces with a pause before each.
type slowReader struct {
	data  []byte
	step  int
	pause time.Duration
}

func (s *slowReader) Read(p []byte) (int, error) {
	if len(s.data) == 0 {
		return 0, io.EOF
	}
	time.Sleep(s.pause)
	n := copy(p, s.data[:min(s.step, len(s.data))])
	s.data = s.data[n:]
	return n, nil
}

// Only the raw upload outlives the server's read timeout.
func TestRunImagesReadTimeout(t *testing.T) {
	const readTimeout = 500 * time.Millisecond
	e := newImgEnv(t, imgSetup{opts: server.Options{ReadTimeout: readTimeout}})
	file := testimage.PNG(100, 100, 1)
	trickle := func(body []byte, contentType, key string) (int, error) {
		req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/api/v1/images",
			&slowReader{data: body, step: len(body)/6 + 1, pause: readTimeout / 3})
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = int64(len(body))
		req.Header.Set("Authorization", "Bearer "+e.human)
		req.Header.Set("Content-Type", contentType)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, nil
	}
	if code, err := trickle(file, "image/png", "slow"); err != nil || code != http.StatusCreated {
		t.Errorf("slow raw upload = %d, %v; want 201", code, err)
	}
	body := []byte(`{"data":"` + base64.StdEncoding.EncodeToString(file) + `"}`)
	if code, err := trickle(body, "application/json", ""); err == nil && code < 300 {
		t.Errorf("slow JSON upload = %d; want it cut off by the read timeout", code)
	}
}
