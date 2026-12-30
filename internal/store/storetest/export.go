// SPDX-License-Identifier: Apache-2.0

package storetest

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/attempts"
	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/export"
	"github.com/chan-labs/quizzotic/internal/imagefile"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/quizzes"
	"github.com/chan-labs/quizzotic/internal/review"
	"github.com/chan-labs/quizzotic/internal/seed"
	"github.com/chan-labs/quizzotic/internal/settings"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/tags"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

// ExportFixture is the data RichFixture wrote.
type ExportFixture struct {
	// Owner is the user with a row in every exported table; Other is a second
	// user whose data must never appear in Owner's export.
	Owner, Other domain.ID
}

// RichFixture fills an empty, migrated store with data in every exported
// table, built through the real services where they exist: problems with
// several versions (minor and major), a draft, an archived and a deleted
// problem, tags with aliases and mappings, tag operations that were applied,
// reverted, proposed, rejected and split, quizzes (one deleted), review and
// quiz sessions, seed keys, per-user settings, identities and an attempt log
// that includes an open attempt rated afterwards. A second user owns a little
// of everything too.
func RichFixture(t testing.TB, st store.Store) ExportFixture {
	t.Helper()
	ctx := t.Context()
	clock := domain.NewFakeClock(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC))
	ids := domain.NewIDGenerator(clock)
	tick := func() time.Time { clock.Advance(time.Minute); return clock.Now() }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	f64, i := func(v float64) *float64 { return &v }, func(v int) *int { return &v }
	str := func(v string) *string { return &v }
	owner := auth.User{ID: ids.New(), DisplayName: "Export Owner", Email: "owner@example.com", CreatedAt: tick(),
		Scheduling: auth.Scheduling{DesiredRetention: f64(0.85), LearningSteps: []string{"1m", "10m"}, NewPerDay: i(7),
			MaxReviewsPerDay: i(150), NewInterval: i(2), WeakTagBoost: f64(1.5), RolloverHour: i(4), Timezone: str("Europe/Berlin")}}
	other := auth.User{ID: ids.New(), DisplayName: "Someone Else", Email: "other@example.com", CreatedAt: tick()}
	for _, u := range []auth.User{owner, other} {
		must(st.Users().Create(ctx, u))
		_, err := st.Identities().InsertIfAbsent(ctx, auth.Identity{ID: ids.New(), UserID: u.ID,
			Issuer: "https://idp.example.com", Subject: "sub-" + u.DisplayName, CreatedAt: tick(), LastSeenAt: tick()})
		must(err)
	}
	human := domain.Actor{Kind: domain.ActorHuman, UserID: owner.ID, ClientID: "quizzotic-web"}
	agent := domain.Actor{Kind: domain.ActorAgent, UserID: owner.ID, ClientID: "curator"}
	system := domain.Actor{Kind: domain.ActorSystem}

	// Problems. Payload key order and spacing differ on purpose: Postgres
	// stores jsonb, so the export must canonicalize.
	newProblem := func(u auth.User, by domain.Actor, status problems.Status, typ, prompt, payload string) problems.Problem {
		p := problems.Problem{ID: ids.New(), OwnerID: u.ID, Status: status, CurrentVersion: 1, CreatedBy: by, CreatedAt: tick()}
		p.UpdatedAt = p.CreatedAt
		v := problems.Version{ProblemID: p.ID, Version: 1, Type: typ, Prompt: prompt, Payload: json.RawMessage(payload),
			Explanation: "because <b>reasons</b> & more", Source: "textbook p. 4", ChangeKind: problems.ChangeMajor, CreatedBy: by, CreatedAt: p.CreatedAt}
		must(st.Problems().Create(ctx, u.ID, p, v))
		return p
	}
	p1 := newProblem(owner, human, problems.StatusLive, problems.TypeMCQ, "Which is a Go keyword?",
		`{"choices":[{"id":"a","text":"func"},{"id":"b","text":"def"}],"correct":["a"],"multi":false}`)
	p2 := newProblem(owner, agent, problems.StatusLive, problems.TypeCloze, "A slice has a {{c1}} and a capacity.",
		`{"blanks":{"c1":["length","len"]},"note":  "ünïcode ✓"}`)
	p3 := newProblem(owner, human, problems.StatusLive, problems.TypeOpen, "Explain goroutines.",
		`{"z":null,"reference_answer":"lightweight threads","a":[1,2.5,{"y":true,"b":false}]}`)
	p4 := newProblem(owner, system, problems.StatusDraft, problems.TypeOpen, "Draft question?", `{"reference_answer":"x"}`)
	p5 := newProblem(owner, human, problems.StatusArchived, problems.TypeOpen, "Old question?", `{"reference_answer":"y"}`)
	p6 := newProblem(owner, human, problems.StatusLive, problems.TypeOpen, "Deleted question?", `{"reference_answer":"z"}`)
	must(st.Problems().SoftDelete(ctx, owner.ID, p6.ID, tick()))
	otherProblem := newProblem(other, domain.Actor{Kind: domain.ActorHuman, UserID: other.ID}, problems.StatusLive,
		problems.TypeOpen, "Not yours", `{"reference_answer":"secret"}`)
	for _, a := range []struct {
		p    problems.Problem
		kind problems.ChangeKind
		text string
	}{{p1, problems.ChangeMinor, "Which of these is a Go keyword?"}, {p1, problems.ChangeMajor, "Pick the Go keyword."}, {p3, problems.ChangeMinor, "Explain goroutines briefly."}} {
		_, err := st.Problems().AppendVersion(ctx, owner.ID, a.p.ID, problems.Version{ProblemID: a.p.ID, Type: problems.TypeOpen,
			Prompt: a.text, Payload: json.RawMessage(`{"reference_answer":"edited","choices":[{"id":"a","text":"func"},{"id":"b","text":"def"}],"correct":["a"],"multi":false}`),
			ChangeKind: a.kind, CreatedBy: agent, CreatedAt: tick()})
		must(err)
	}

	// Tags, mappings, and every kind of tag operation, through the service.
	ts := tags.NewService(store.TagsTx(st), clock, ids)
	tag := func(slug string) tags.Tag {
		tg, err := ts.Create(ctx, owner.ID, tags.CreateInput{Slug: slug, Name: strings.ToUpper(slug), Description: "about " + slug})
		must(err)
		clock.Advance(time.Minute)
		return tg
	}
	golang, goLang, goTag, data, maths, spare := tag("golang"), tag("go-lang"), tag("go"), tag("data"), tag("math"), tag("spare")
	setTags := func(p problems.Problem, refs ...string) {
		_, err := ts.SetProblemTags(ctx, owner.ID, p.ID, refs)
		must(err)
	}
	setTags(p1, "golang", "go")
	setTags(p2, "go-lang", "math")
	setTags(p3, "golang", "data")
	setTags(p4, "data")
	setTags(p5, "math", "spare")
	_, _, _, _ = spare, maths, goLang, golang
	_ = data
	propose := func(kind tags.OpKind, payload any, apply bool) tags.Operation {
		raw, err := json.Marshal(payload)
		must(err)
		clock.Advance(time.Minute)
		d, err := ts.Propose(ctx, owner.ID, human, tags.ProposeInput{Kind: kind, Payload: raw, Apply: apply})
		must(err)
		return d.Operation
	}
	propose(tags.OpRename, tags.RenameInput{Tag: "math", Slug: str("maths"), Name: str("Maths")}, true)
	reverted := propose(tags.OpMerge, tags.MergeInput{Sources: []string{"golang"}, Target: "go"}, true)
	clock.Advance(time.Minute)
	_, err := ts.RevertOperation(ctx, owner.ID, agent, reverted.ID)
	must(err)
	propose(tags.OpMerge, tags.MergeInput{Sources: []string{"go-lang"}, Target: "go"}, true)
	propose(tags.OpRename, tags.RenameInput{Tag: "spare", Name: str("Spare tag")}, false)
	rejected := propose(tags.OpRename, tags.RenameInput{Tag: "spare", Slug: str("spare-parts")}, false)
	clock.Advance(time.Minute)
	_, err = ts.RejectOperation(ctx, owner.ID, human, rejected.ID)
	must(err)
	clock.Advance(time.Minute)
	_, err = ts.Split(ctx, owner.ID, human, tags.SplitInput{Source: "data",
		Targets:      []tags.SplitTarget{{New: &tags.CreateInput{Name: "Data A"}}, {New: &tags.CreateInput{Name: "Data B"}}},
		Assignments:  map[domain.ID][]string{p3.ID: {"data-a"}, p4.ID: {"data-a", "data-b"}},
		RetireSource: true})
	must(err)
	otherTag, err := tags.NewService(store.TagsTx(st), clock, ids).Create(ctx, other.ID, tags.CreateInput{Name: "Private"})
	must(err)
	_, err = tags.NewService(store.TagsTx(st), clock, ids).SetProblemTags(ctx, other.ID, otherProblem.ID, []string{otherTag.Slug})
	must(err)

	// Quizzes.
	newQuiz := func(u domain.ID, title string, status quizzes.Status, items ...domain.ID) quizzes.Quiz {
		q := quizzes.Quiz{ID: ids.New(), OwnerID: u, Title: title, Description: "d " + title, Status: status,
			CreatedBy: domain.Actor{Kind: domain.ActorHuman, UserID: u}, CreatedAt: tick()}
		q.UpdatedAt = q.CreatedAt
		must(st.Quizzes().Create(ctx, u, q))
		if len(items) > 0 {
			must(st.Quizzes().SetItems(ctx, u, q.ID, items, tick()))
		}
		return q
	}
	quiz := newQuiz(owner.ID, "Go basics", quizzes.StatusLive, p3.ID, p1.ID, p2.ID)
	gone := newQuiz(owner.ID, "Retired quiz", quizzes.StatusDraft, p1.ID)
	must(st.Quizzes().SoftDelete(ctx, owner.ID, gone.ID, tick()))
	newQuiz(other.ID, "Not yours", quizzes.StatusLive, otherProblem.ID)

	// Sessions: a review session that grew and completed, and a quiz session.
	rs := review.Session{ID: ids.New(), UserID: owner.ID, Kind: review.SessionReview, CreatedAt: tick(),
		Items: []review.Item{{ProblemID: p1.ID, Epoch: 1, Kind: review.ItemNew}, {ProblemID: p2.ID, Epoch: 1, Kind: review.ItemNew}}}
	must(st.Sessions().Create(ctx, owner.ID, rs))
	must(st.Sessions().AppendItems(ctx, owner.ID, rs.ID, 2, []review.Item{{ProblemID: p1.ID, Epoch: 1, Kind: review.ItemReview}}))
	must(st.Sessions().Complete(ctx, owner.ID, rs.ID, tick()))
	qs := review.Session{ID: ids.New(), UserID: owner.ID, Kind: review.SessionQuiz, QuizID: quiz.ID, CreatedAt: tick(),
		Items: []review.Item{{ProblemID: p3.ID, Epoch: 1, Kind: "quiz"}}}
	must(st.Sessions().Create(ctx, owner.ID, qs))

	// Seed keys.
	must(st.SeedKeys().Put(ctx, owner.ID, seed.KindProblem, "go/keyword", seed.Entry{EntityID: p1.ID, Digest: "d1"}, tick()))
	must(st.SeedKeys().Put(ctx, owner.ID, seed.KindTag, "go", seed.Entry{EntityID: goTag.ID, Digest: "d2"}, tick()))
	must(st.SeedKeys().Put(ctx, owner.ID, seed.KindQuiz, "basics", seed.Entry{EntityID: quiz.ID, Digest: "d3"}, tick()))

	// Attempts: all three client kinds, an unscored/unrated open attempt that
	// is rated afterwards, a session attempt, an older epoch.
	attempt := func(u domain.ID, p problems.Problem, version, epoch int, by domain.Actor, resp string, auto *bool, score *float64, rating *int, session domain.ID) attempts.Attempt {
		a := attempts.Attempt{ID: ids.New(), UserID: u, ProblemID: p.ID, ProblemVersion: version, CardEpoch: epoch,
			SessionID: session, Response: json.RawMessage(resp), AutoCorrect: auto, Score: score, Rating: rating,
			LatencyMS: 1200 + epoch, AnsweredAt: tick(), Client: by}
		must(st.Attempts().Create(ctx, u, a))
		return a
	}
	yes, no := true, false
	rate := func(n int) *int { return &n }
	attempt(owner.ID, p1, 1, 1, human, `{"choices":["a"]}`, &yes, f64(1), rate(3), domain.Nil)
	attempt(owner.ID, p1, 3, 2, human, `{"choices":["b"]}`, &no, f64(0), rate(1), rs.ID)
	attempt(owner.ID, p1, 3, 2, human, `{"choices":["a"]}`, &yes, f64(1), rate(4), rs.ID)
	attempt(owner.ID, p2, 1, 1, human, `{"blanks":{"c1":"len"}}`, &yes, f64(0.5), nil, domain.Nil)
	open := attempt(owner.ID, p3, 1, 1, human, `{"text":"threads <3"}`, nil, nil, nil, qs.ID)
	attempt(owner.ID, p3, 2, 1, system, `{"text":"again"}`, nil, f64(0.75), rate(3), domain.Nil)
	must(st.Attempts().SetRating(ctx, owner.ID, open.ID, 2, f64(0.5)))
	attempt(other.ID, otherProblem, 1, 1, domain.Actor{Kind: domain.ActorHuman, UserID: other.ID}, `{"text":"private"}`, nil, f64(1), rate(3), domain.Nil)

	// Settings: the user row already carries overrides; touch them through the repo too.
	must(st.Settings().Replace(ctx, owner.ID, settings.Overrides{DesiredRetention: f64(0.9), NewPerDay: i(9),
		MaxReviewsPerDay: i(120), NewInterval: i(3), WeakTagBoost: f64(2), RolloverHour: i(5), Timezone: str("Asia/Tokyo")}))
	return ExportFixture{Owner: owner.ID, Other: other.ID}
}

// ExportBytes exports one user's archive through a fresh export service over
// s. Without a bucket, image files are listed as missing.
func ExportBytes(t testing.TB, s store.Store, owner domain.ID, opts ...export.Option) []byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := exportService(s, opts...).Export(t.Context(), owner, &buf); err != nil {
		t.Fatalf("export: %v", err)
	}
	return buf.Bytes()
}

// ImportBytes imports a version 2 archive, or a version 1 document, into s
// with the real projection rebuild.
func ImportBytes(t testing.TB, s store.Store, doc []byte, opts ...export.Option) (export.Summary, error) {
	t.Helper()
	svc := exportService(s, opts...)
	if !bytes.HasPrefix(doc, []byte("PK")) {
		return svc.Import(t.Context(), bytes.NewReader(doc))
	}
	z, err := export.OpenArchive(bytes.NewReader(doc), int64(len(doc)))
	if err != nil {
		return export.Summary{}, err
	}
	return svc.ImportArchive(t.Context(), z, export.ImportOptions{})
}

func exportService(s store.Store, opts ...export.Option) *export.Service {
	return store.NewMastery(store.DefaultCards(), domain.SystemClock{}).ExportService(s, nil, opts...)
}

// ArchiveEntries returns the entries of an archive by name.
func ArchiveEntries(t testing.TB, archive []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("not a ZIP: %v", err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		if _, dup := out[f.Name]; dup {
			t.Fatalf("entry %s twice", f.Name)
		}
		out[f.Name] = data
	}
	return out
}

// PackArchive builds an archive from entries, export.json first.
func PackArchive(t testing.TB, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(entries[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// MemoryBucket is a bucket.Bucket in memory. Set Down to make it fail, and
// OnGet to act while an export reads.
type MemoryBucket struct {
	mu      sync.Mutex
	Objects map[string][]byte
	Down    bool
	OnGet   func(key string)
}

// NewMemoryBucket returns an empty bucket.
func NewMemoryBucket() *MemoryBucket { return &MemoryBucket{Objects: map[string][]byte{}} }

// Put implements bucket.Bucket.
func (m *MemoryBucket) Put(_ context.Context, key string, data []byte, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Down {
		return bucket.ErrUnavailable
	}
	m.Objects[key] = bytes.Clone(data)
	return nil
}

// Get implements bucket.Bucket.
func (m *MemoryBucket) Get(_ context.Context, key string) (bucket.Object, error) {
	if m.OnGet != nil {
		m.OnGet(key)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Down {
		return bucket.Object{}, bucket.ErrUnavailable
	}
	data, ok := m.Objects[key]
	if !ok {
		return bucket.Object{}, bucket.ErrNotFound
	}
	return bucket.Object{Body: io.NopCloser(bytes.NewReader(data)), Size: int64(len(data))}, nil
}

// Delete implements bucket.Bucket.
func (m *MemoryBucket) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Down {
		return bucket.ErrUnavailable
	}
	delete(m.Objects, key)
	return nil
}

// imageIDs makes AddImage's IDs sort in the order of the calls.
var imageIDs = domain.NewIDGenerator(domain.SystemClock{})

// AddImage saves a PNG as a ready image of owner, its file in b, referenced by
// the given problem version unless problem is the zero ID.
func AddImage(t testing.TB, st store.Store, b *MemoryBucket, owner, problem domain.ID, version int, seed uint64) images.Image {
	t.Helper()
	file, err := imagefile.Clean(testimage.PNG(4, 4, seed), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC).Add(time.Duration(seed) * time.Second)
	sum := sha256.Sum256(file.Data)
	img := images.Image{ID: imageIDs.New(), OwnerID: owner,
		SHA256: hex.EncodeToString(sum[:]), MediaType: file.Type, Bytes: int64(len(file.Data)),
		Width: file.Width, Height: file.Height, Frames: file.Frames, State: images.StateReady,
		UnreferencedSince: at, CreatedBy: domain.Actor{Kind: domain.ActorHuman, UserID: owner}, CreatedAt: at}
	if err := st.Images().Insert(t.Context(), owner, img); err != nil {
		t.Fatal(err)
	}
	if !problem.IsNil() {
		if err := st.Images().AddRefs(t.Context(), owner, problem, version, []domain.ID{img.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.Put(t.Context(), img.Key(), file.Data, string(file.Type)); err != nil {
		t.Fatal(err)
	}
	return img
}

// AddExportImages gives the fixture's owner two referenced images and one
// without a reference, and gives the other user one.
func AddExportImages(t testing.TB, st store.Store, b *MemoryBucket, fx ExportFixture) []images.Image {
	t.Helper()
	ps, err := st.Problems().List(t.Context(), fx.Owner, problems.ListFilter{Limit: 2})
	if err != nil || len(ps) < 2 {
		t.Fatalf("problems = %d, %v", len(ps), err)
	}
	out := []images.Image{
		AddImage(t, st, b, fx.Owner, ps[0].ID, 1, 1),
		AddImage(t, st, b, fx.Owner, ps[1].ID, 1, 2),
		AddImage(t, st, b, fx.Owner, domain.ID{}, 0, 3),
	}
	AddImage(t, st, b, fx.Other, domain.ID{}, 0, 4)
	return out
}

func runExport(t *testing.T, newStore NewStore) {
	ctx := t.Context()
	// document is export.json of an archive.
	document := func(t *testing.T, archive []byte) []byte {
		t.Helper()
		return ArchiveEntries(t, archive)["export.json"]
	}
	// source is the rich fixture with images.
	source := func(t *testing.T) (store.Store, ExportFixture, *MemoryBucket, []images.Image) {
		t.Helper()
		s, _ := newStore(t)
		fx := RichFixture(t, s)
		b := NewMemoryBucket()
		return s, fx, b, AddExportImages(t, s, b, fx)
	}

	t.Run("exports only the owner's rows, in a stable order", func(t *testing.T) {
		s, fx, b, _ := source(t)
		archive := ExportBytes(t, s, fx.Owner, export.WithBucket(b))
		entries := ArchiveEntries(t, archive)
		doc := entries["export.json"]
		for _, secret := range []string{fx.Other.String(), "other@example.com", "Not yours", "private", "Private"} {
			if bytes.Contains(doc, []byte(secret)) {
				t.Errorf("export contains another user's data (%q)", secret)
			}
		}
		var parsed struct {
			Format  string                       `json:"format"`
			Version int                          `json:"version"`
			Tables  map[string][]json.RawMessage `json:"tables"`
			Counts  map[string]int               `json:"counts"`
		}
		if err := json.Unmarshal(doc, &parsed); err != nil {
			t.Fatal(err)
		}
		if parsed.Format != export.FormatName || parsed.Version != 2 {
			t.Errorf("format = %q, version %d", parsed.Format, parsed.Version)
		}
		for _, tb := range export.Tables {
			if len(parsed.Tables[tb.Name]) == 0 {
				t.Errorf("fixture left %s empty, so it is not covered", tb.Name)
			}
			if parsed.Counts[tb.Name] != len(parsed.Tables[tb.Name]) {
				t.Errorf("counts[%s] = %d, rows = %d", tb.Name, parsed.Counts[tb.Name], len(parsed.Tables[tb.Name]))
			}
		}
		if len(entries) != 5 || string(entries["missing.json"]) != `{"missing":[]}`+"\n" {
			t.Errorf("%d entries, missing = %s; want the document, 3 files and an empty list", len(entries), entries["missing.json"])
		}
		if again := ExportBytes(t, s, fx.Owner, export.WithBucket(b)); !bytes.Equal(archive, again) {
			t.Error("two exports of the same data differ")
		}
		if _, err := exportService(s).Export(ctx, domain.NewIDGenerator(domain.SystemClock{}).New(), &bytes.Buffer{}); !errors.Is(err, export.ErrNotFound) {
			t.Errorf("exporting an unknown user = %v", err)
		}
	})

	t.Run("pending and deleting images are left out", func(t *testing.T) {
		s, fx, b, imgs := source(t)
		ids := domain.NewIDGenerator(domain.SystemClock{})
		var left []string
		for i, state := range []images.State{images.StatePending, images.StateDeleting} {
			img := imgs[0]
			img.ID, img.State, img.SHA256 = ids.New(), state, strings.Repeat(string(rune('a'+i)), 64)
			if err := s.Images().Insert(ctx, fx.Owner, img); err != nil {
				t.Fatal(err)
			}
			left = append(left, img.ID.String())
		}
		doc := document(t, ExportBytes(t, s, fx.Owner, export.WithBucket(b)))
		for _, id := range left {
			if bytes.Contains(doc, []byte(id)) {
				t.Errorf("export holds image %s, which is not ready", id)
			}
		}
	})

	t.Run("a file that cannot be read is listed", func(t *testing.T) {
		s, fx, b, imgs := source(t)
		b.Objects[imgs[1].Key()] = []byte("not the file")
		flipped := AddImage(t, s, b, fx.Owner, domain.ID{}, 0, 8)
		b.Objects[flipped.Key()][flipped.Bytes/2] ^= 1
		// Collected after the snapshot: the row is exported, the file is gone.
		b.OnGet = func(key string) {
			if key == imgs[0].Key() {
				_ = b.Delete(ctx, imgs[2].Key())
			}
		}
		entries := ArchiveEntries(t, ExportBytes(t, s, fx.Owner, export.WithBucket(b)))
		var got struct{ Missing []export.Missing }
		if err := json.Unmarshal(entries["missing.json"], &got); err != nil {
			t.Fatal(err)
		}
		want := []export.Missing{{ImageID: imgs[1].ID.String(), Reason: export.ReasonDamaged},
			{ImageID: imgs[2].ID.String(), Reason: export.ReasonNotFound},
			{ImageID: flipped.ID.String(), Reason: export.ReasonDamaged}}
		if !slices.Equal(got.Missing, want) || len(entries) != 3 {
			t.Errorf("missing = %+v, %d entries", got.Missing, len(entries))
		}
	})

	t.Run("an outage during an export lists the rest without trying each", func(t *testing.T) {
		s, fx, b, _ := source(t)
		for seed := range uint64(5) {
			AddImage(t, s, b, fx.Owner, domain.ID{}, 0, 20+seed)
		}
		gets := 0
		b.OnGet = func(string) {
			// The probe and the first file are served.
			if gets++; gets > 2 {
				b.Down = true
			}
		}
		entries := ArchiveEntries(t, ExportBytes(t, s, fx.Owner, export.WithBucket(b)))
		var got struct{ Missing []export.Missing }
		if err := json.Unmarshal(entries["missing.json"], &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Missing) != 7 || got.Missing[6].Reason != export.ReasonUnreadable || gets != 5 {
			t.Errorf("%d missing after %d reads: %+v", len(got.Missing), gets, got.Missing)
		}
	})

	t.Run("refused reads of missing files do not stop an export", func(t *testing.T) {
		s, fx, b, _ := source(t)
		var want int
		for seed := range uint64(5) {
			img := AddImage(t, s, b, fx.Owner, domain.ID{}, 0, 30+seed)
			if seed < 4 {
				delete(b.Objects, img.Key())
				want++
			}
		}
		// As a service does for credentials that cannot list the bucket.
		entries := ArchiveEntries(t, ExportBytes(t, s, fx.Owner, export.WithBucket(refusing{b})))
		var got struct{ Missing []export.Missing }
		if err := json.Unmarshal(entries["missing.json"], &got); err != nil {
			t.Fatal(err)
		}
		// Three files of the fixture and the last added are there.
		if len(got.Missing) != want || len(entries) != 2+4 {
			t.Errorf("%d missing, %d entries: %+v", len(got.Missing), len(entries), got.Missing)
		}
	})

	t.Run("a bucket that does not answer fails before anything is written", func(t *testing.T) {
		s, fx, b, _ := source(t)
		b.Down = true
		var out bytes.Buffer
		if _, err := exportService(s, export.WithBucket(b)).Export(ctx, fx.Owner, &out); !errors.Is(err, export.ErrBucketUnavailable) || out.Len() != 0 {
			t.Errorf("err = %v, %d bytes written", err, out.Len())
		}
	})

	t.Run("a snapshot does not see later writes", func(t *testing.T) {
		s, fx, b, _ := source(t)
		count := func(repo export.Repo) int {
			t.Helper()
			rows, err := repo.Read(ctx, fx.Owner, exportTable(t, "images"), nil, 100)
			if err != nil {
				t.Fatal(err)
			}
			return len(rows)
		}
		// Through the adapter the export reads with.
		err := store.ExportTx(s).ReadSnapshot(ctx, func(repo export.Repo) error {
			before := count(repo)
			AddImage(t, s, b, fx.Owner, domain.ID{}, 0, 9)
			if after, outside := count(repo), count(s.Export()); after != before || outside != before+1 {
				t.Errorf("in the snapshot %d then %d images, outside %d", before, after, outside)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("read pages in key order", func(t *testing.T) {
		s, fx, _, _ := source(t)
		for _, tb := range export.Tables {
			all, err := s.Export().Read(ctx, fx.Owner, tb, nil, 1000)
			if err != nil {
				t.Fatalf("%s: %v", tb.Name, err)
			}
			var paged []export.Row
			var after export.Row
			for {
				page, err := s.Export().Read(ctx, fx.Owner, tb, after, 2)
				if err != nil {
					t.Fatalf("%s page: %v", tb.Name, err)
				}
				paged = append(paged, page...)
				if len(page) < 2 {
					break
				}
				after = page[len(page)-1]
			}
			if len(paged) != len(all) {
				t.Errorf("%s: paged %d rows, whole read %d", tb.Name, len(paged), len(all))
			}
		}
	})

	t.Run("import restores everything and rebuilds projections", func(t *testing.T) {
		src, fx, b, imgs := source(t)
		archive := ExportBytes(t, src, fx.Owner, export.WithBucket(b))

		dst, _ := newStore(t)
		to := NewMemoryBucket()
		sum, err := ImportBytes(t, dst, archive, export.WithBucket(to))
		if err != nil {
			t.Fatalf("import: %v", err)
		}
		if sum.UserID != fx.Owner || sum.Rows["attempts"] != 6 || sum.Files != 3 || sum.WithoutFile != 0 {
			t.Errorf("summary = %+v", sum)
		}
		for _, img := range imgs {
			if !bytes.Equal(to.Objects[img.Key()], b.Objects[img.Key()]) {
				t.Errorf("image %s: file not restored", img.ID)
			}
		}
		if again := ExportBytes(t, dst, fx.Owner, export.WithBucket(to)); !bytes.Equal(archive, again) {
			t.Errorf("re-export differs:\n%s\n----\n%s", document(t, archive), document(t, again))
		}
		cards, err := dst.Cards().List(ctx, fx.Owner)
		if err != nil || len(cards) == 0 {
			t.Errorf("cards after import = %d, %v (want a rebuilt projection)", len(cards), err)
		}
		// The append-only rule survives the import.
		if err := dst.WithTx(ctx, func(tx store.Store) error {
			return tx.Attempts().SetRating(ctx, fx.Owner, mustFirstAttempt(t, dst, fx.Owner), 1, nil)
		}); err == nil {
			t.Error("a rated attempt accepted a second rating after import")
		}
	})

	t.Run("a version 1 document still imports", func(t *testing.T) {
		src, _ := newStore(t)
		fx := RichFixture(t, src)
		dst, _ := newStore(t)
		if _, err := ImportBytes(t, dst, Version1(t, document(t, ExportBytes(t, src, fx.Owner)))); err != nil {
			t.Fatalf("import: %v", err)
		}
		if !bytes.Equal(document(t, ExportBytes(t, src, fx.Owner)), document(t, ExportBytes(t, dst, fx.Owner))) {
			t.Error("a version 1 import differs from its source")
		}
	})

	t.Run("import refuses a non-empty instance and leaves it untouched", func(t *testing.T) {
		src, fx, b, _ := source(t)
		archive := ExportBytes(t, src, fx.Owner, export.WithBucket(b))

		dst, _ := newStore(t)
		RichFixture(t, dst)
		before := ExportBytes(t, dst, mustSole(t, dst))
		to := NewMemoryBucket()
		if _, err := ImportBytes(t, dst, archive, export.WithBucket(to)); !errors.Is(err, export.ErrNotEmpty) {
			t.Fatalf("import into a non-empty instance = %v", err)
		}
		if after := ExportBytes(t, dst, mustSole(t, dst)); !bytes.Equal(before, after) || len(to.Objects) != 0 {
			t.Error("a refused import changed the instance or its bucket")
		}
	})

	t.Run("collection after an import leaves used images alone", func(t *testing.T) {
		src, fx, b, imgs := source(t)
		archive := ExportBytes(t, src, fx.Owner, export.WithBucket(b))
		dst, _ := newStore(t)
		to := NewMemoryBucket()
		if _, err := ImportBytes(t, dst, archive, export.WithBucket(to)); err != nil {
			t.Fatal(err)
		}
		// Long after every grace period.
		clock := domain.NewFakeClock(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
		stats, err := images.NewCollector(store.ImageCollection(dst), to, clock, slog.New(slog.DiscardHandler)).Collect(ctx)
		if err != nil || stats.Marked != 1 || stats.Deleted != 1 {
			t.Fatalf("collection = %+v, %v, want only the unreferenced image", stats, err)
		}
		for i, img := range imgs {
			used := i < 2
			_, gerr := dst.Images().Get(ctx, fx.Owner, img.ID)
			if _, ok := to.Objects[img.Key()]; ok != used || (gerr == nil) != used {
				t.Errorf("image %d: file kept = %v, row err = %v", i, ok, gerr)
			}
		}
	})

	t.Run("a bad archive imports nothing", func(t *testing.T) {
		src, fx, b, imgs := source(t)
		archive := ExportBytes(t, src, fx.Owner, export.WithBucket(b))
		file := "images/" + imgs[0].ID.String()
		doc := string(document(t, archive))
		hash := `"sha256":"` + imgs[0].SHA256 + `"`
		edit := func(old, repl string) func(map[string][]byte) {
			return func(e map[string][]byte) {
				if !strings.Contains(doc, old) {
					t.Fatalf("the document lacks %s", old)
				}
				e["export.json"] = []byte(strings.Replace(doc, old, repl, 1))
			}
		}
		row := func(old, repl string) func(map[string][]byte) {
			start := strings.Index(doc, hash)
			start = strings.LastIndex(doc[:start], "{\"bytes\"")
			end := start + strings.Index(doc[start:], "}") + 1
			return edit(doc[start:end], strings.Replace(doc[start:end], old, repl, 1))
		}
		cases := map[string]func(map[string][]byte){
			"second user_id":     edit(`,"counts":`, `,"user_id":"`+fx.Other.String()+`","counts":`),
			"repeated format":    edit(`,"version":2`, `,"format":"quizzotic-export","version":2`),
			"repeated tables":    edit(`,"counts":`, `,"tables":{},"counts":`),
			"repeated column":    edit(`"display_name":`, `"display_name":"x","display_name":`),
			"repeated count":     edit(`"counts":{`, `"counts":{"users":1,`),
			"unknown count":      edit(`"counts":{`, `"counts":{"x":0,`),
			"truncated document": func(e map[string][]byte) { e["export.json"] = e["export.json"][:len(doc)/2] },
			"wrong version":      edit(`"version":2`, `"version":99`),
			"version 1 inside":   edit(`"version":2`, `"version":1`),
			"wrong counts":       edit(`"counts":{"attempts":6,`, `"counts":{"attempts":9999,`),
			"foreign owner":      edit(`"owner_id":"`+fx.Owner.String()+`"`, `"owner_id":"`+fx.Other.String()+`"`),
			"unknown column":     edit(`"display_name"`, `"nickname"`),
			"path traversal":     func(e map[string][]byte) { e["images/../../etc/passwd"] = []byte("x") },
			"absolute path":      func(e map[string][]byte) { e["/export.json"] = []byte("x") },
			"unexpected entry":   func(e map[string][]byte) { e["notes.txt"] = []byte("x") },
			"upper-case ID": func(e map[string][]byte) {
				e["images/"+strings.ToUpper(imgs[0].ID.String())] = e[file]
			},
			"no missing.json":  func(e map[string][]byte) { delete(e, "missing.json") },
			"unlisted absence": func(e map[string][]byte) { delete(e, file) },
			"listed and present": func(e map[string][]byte) {
				e["missing.json"] = []byte(`{"missing":[{"image_id":"` + imgs[0].ID.String() + `","reason":"not_found"}]}`)
			},
			"listed without a row": func(e map[string][]byte) {
				e["missing.json"] = []byte(`{"missing":[{"image_id":"` + fx.Owner.String() + `","reason":"not_found"}]}`)
			},
			"file without a row": func(e map[string][]byte) { e["images/"+fx.Owner.String()] = e[file] },
			"wrong hash":         func(e map[string][]byte) { e[file] = testimage.PNG(4, 4, 77) },
			"longer file":        func(e map[string][]byte) { e[file] = append(e[file], 0) },
			"huge file":          func(e map[string][]byte) { e[file] = make([]byte, 30<<20) },
			"wrong width":        row(`"width":4`, `"width":5`),
			"wrong type":         row(`image/png`, `image/gif`),
			"absurd size":        row(`"bytes":`, `"bytes":99999999999`),
			"pending row":        row(`"state":"ready"`, `"state":"pending"`),
			"bad hash":           row(imgs[0].SHA256, "xyz"),
			"reference to nothing": edit(`"image_id":"`+imgs[0].ID.String()+`"`,
				`"image_id":"`+fx.Owner.String()+`"`),
			"not an image": func(e map[string][]byte) {
				bad := []byte("<svg onload=alert(1)>")
				sum := sha256.Sum256(bad)
				s := strings.Replace(doc, hash, `"sha256":"`+hex.EncodeToString(sum[:])+`"`, 1)
				s = strings.Replace(s, `{"bytes":`+strconv.FormatInt(imgs[0].Bytes, 10)+`,`,
					`{"bytes":`+strconv.Itoa(len(bad))+`,`, 1)
				e["export.json"], e[file] = []byte(s), bad
			},
		}
		for name, mutate := range cases {
			// A subtest each, so that every case's store is closed before the next.
			t.Run(name, func(t *testing.T) {
				entries := ArchiveEntries(t, archive)
				mutate(entries)
				dst, _ := newStore(t)
				to := NewMemoryBucket()
				if _, err := ImportBytes(t, dst, PackArchive(t, entries), export.WithBucket(to)); !errors.Is(err, export.ErrInvalid) {
					t.Errorf("err = %v, want ErrInvalid", err)
				}
				if has, _ := dst.Export().HasUsers(ctx); has || len(to.Objects) != 0 {
					t.Error("a refused import left rows or files behind")
				}
			})
		}
		dst, _ := newStore(t)
		if _, err := ImportBytes(t, dst, archive[:len(archive)-30], export.WithBucket(NewMemoryBucket())); !errors.Is(err, export.ErrInvalid) {
			t.Errorf("truncated archive: %v", err)
		}
		if _, err := ImportBytes(t, dst, []byte(doc), export.WithBucket(NewMemoryBucket())); !errors.Is(err, export.ErrInvalid) {
			t.Errorf("a bare version 2 document: %v", err)
		}
	})

	t.Run("a bucket that fails during an import commits nothing", func(t *testing.T) {
		src, fx, b, _ := source(t)
		archive := ExportBytes(t, src, fx.Owner, export.WithBucket(b))
		dst, _ := newStore(t)
		to := NewMemoryBucket()
		to.Down = true
		if _, err := ImportBytes(t, dst, archive, export.WithBucket(to)); !errors.Is(err, bucket.ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
		if has, _ := dst.Export().HasUsers(ctx); has {
			t.Error("rows were committed without their files")
		}
		if _, err := ImportBytes(t, dst, archive); !errors.Is(err, export.ErrNoBucket) {
			t.Errorf("without a bucket: %v", err)
		}
	})
}

// refusing reports a missing object as a refused read.
type refusing struct{ *MemoryBucket }

func (r refusing) Get(ctx context.Context, key string) (bucket.Object, error) {
	obj, err := r.MemoryBucket.Get(ctx, key)
	if errors.Is(err, bucket.ErrNotFound) {
		return obj, bucket.ErrUnavailable
	}
	return obj, err
}

// Version1 rewrites the export.json of a version 2 archive as version 1 wrote
// it: no image tables, members in the same order.
func Version1(t testing.TB, document []byte) []byte {
	t.Helper()
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(document))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	tables, counts := doc["tables"].(map[string]any), doc["counts"].(map[string]any)
	var b bytes.Buffer
	enc := func(v any) []byte {
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	fmt.Fprintf(&b, `{"format":"quizzotic-export","version":1,"user_id":%s,"tables":{`, enc(doc["user_id"]))
	for _, tb := range export.Tables {
		if tb.Since > 1 {
			delete(counts, tb.Name)
			continue
		}
		if tb.Name != "users" {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%s:%s", enc(tb.Name), enc(append([]any{}, asList(tables[tb.Name])...)))
	}
	fmt.Fprintf(&b, `},"counts":%s}`, enc(counts))
	return b.Bytes()
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func exportTable(t testing.TB, name string) export.Table {
	t.Helper()
	for _, tb := range export.Tables {
		if tb.Name == name {
			return tb
		}
	}
	t.Fatalf("no table %s", name)
	return export.Table{}
}

func mustSole(t testing.TB, s store.Store) domain.ID {
	t.Helper()
	// The fixture has two users; the owner is the first created.
	ids, err := s.Users().ListIDs(t.Context(), domain.ID{}, 10)
	if err != nil || len(ids) == 0 {
		t.Fatalf("users = %v, %v", ids, err)
	}
	return ids[0]
}

func mustFirstAttempt(t testing.TB, s store.Store, owner domain.ID) domain.ID {
	t.Helper()
	as, err := s.Attempts().List(t.Context(), owner, attempts.ListFilter{Limit: 1})
	if err != nil || len(as) == 0 {
		t.Fatalf("attempts = %v, %v", as, err)
	}
	return as[0].ID
}
