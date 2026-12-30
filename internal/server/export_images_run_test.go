// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/export"
	"github.com/chan-labs/quizzotic/internal/server"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/store/sqlite"
	"github.com/chan-labs/quizzotic/internal/store/storetest"
	"github.com/chan-labs/quizzotic/internal/testsupport/testimage"
)

func (e *imgEnv) export(t *testing.T) (map[string][]byte, []byte) {
	t.Helper()
	r := e.send(t, "GET", "/export", e.human, nil, nil)
	if r.code != http.StatusOK || r.header.Get("Content-Type") != "application/zip" {
		t.Fatalf("export = %d %s (%.300s)", r.code, r.header.Get("Content-Type"), r.body)
	}
	return storetest.ArchiveEntries(t, r.body), r.body
}

func missingOf(t *testing.T, entries map[string][]byte) []export.Missing {
	t.Helper()
	var doc struct{ Missing []export.Missing }
	if err := json.Unmarshal(entries["missing.json"], &doc); err != nil {
		t.Fatalf("missing.json = %q: %v", entries["missing.json"], err)
	}
	return doc.Missing
}

// restore imports an archive into a fresh database and the given fake bucket.
func restore(t *testing.T, e *imgEnv, archive []byte) *imgEnv {
	t.Helper()
	db := filepath.Join(t.TempDir(), "restored.db")
	to := newImgEnv(t, imgSetup{idp: e.idp})
	to.stop()
	st, err := sqlite.Open(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, err := bucket.New(to.fake.Options())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storetest.ImportBytes(t, store.Store(st), archive, export.WithBucket(b)); err != nil {
		t.Fatalf("import: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return newImgEnv(t, imgSetup{idp: e.idp, db: db, fake: to.fake})
}

// The server's archive holds the files, restores into an empty instance that
// serves them, and lists a lost file, which uploading it again repairs.
func TestRunExportWithImages(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	kept, lost := testimage.PNG(4, 4, 1), testimage.PNG(5, 5, 2)
	a := e.upload(t, e.human, kept, http.StatusCreated)
	b := e.upload(t, e.human, lost, http.StatusCreated)
	theirs := e.upload(t, e.otherToken(), testimage.PNG(6, 6, 3), http.StatusCreated)
	r := e.send(t, "POST", "/problems", e.human,
		[]byte(`{"type":"open","status":"live","prompt":"![curve](image:`+a.ID+`) ![other](image:`+b.ID+`)","payload":{"reference_answer":"r"}}`),
		map[string]string{"Content-Type": "application/json"})
	if r.code != http.StatusCreated {
		t.Fatalf("create = %d %s", r.code, r.body)
	}

	entries, full := e.export(t)
	if len(entries) != 4 || !bytes.Equal(entries["images/"+a.ID], kept) || !bytes.Equal(entries["images/"+b.ID], lost) {
		t.Fatalf("archive has %d entries, not the two files", len(entries))
	}
	if m := missingOf(t, entries); len(m) != 0 {
		t.Errorf("missing = %+v", m)
	}
	if bytes.Contains(entries["export.json"], []byte(theirs.ID)) {
		t.Error("another user's image in the archive")
	}
	for _, secret := range []string{"test-secret-access-key", "test-access-key-id"} {
		for name, data := range entries {
			if bytes.Contains(data, []byte(secret)) {
				t.Errorf("%s holds a bucket key", name)
			}
		}
	}

	to := restore(t, e, full)
	for id, file := range map[string][]byte{a.ID: kept, b.ID: lost} {
		if r := to.send(t, "GET", "/images/"+id+"/content", to.human, nil, nil); r.code != http.StatusOK || !bytes.Equal(r.body, file) {
			t.Errorf("restored image = %d, %d bytes", r.code, len(r.body))
		}
	}

	// A file lost from the bucket is listed, not fatal.
	e.fake.Remove(e.key(t, b.ID))
	entries, partial := e.export(t)
	if m := missingOf(t, entries); len(m) != 1 || m[0] != (export.Missing{ImageID: b.ID, Reason: export.ReasonNotFound}) {
		t.Errorf("missing = %+v", m)
	}
	to = restore(t, e, partial)
	if r := to.send(t, "GET", "/images/"+b.ID+"/content", to.human, nil, nil); r.code != http.StatusNotFound {
		t.Fatalf("content of an image without a file = %d, want 404", r.code)
	}
	// The same file uploaded again repairs the existing image.
	if got := to.upload(t, to.human, lost, http.StatusOK); got.ID != b.ID {
		t.Fatalf("re-upload made image %s, want %s", got.ID, b.ID)
	}
	if r := to.send(t, "GET", "/images/"+b.ID+"/content", to.human, nil, nil); r.code != http.StatusOK || !bytes.Equal(r.body, lost) {
		t.Errorf("content after the re-upload = %d", r.code)
	}

	// Without a bucket the export still works and lists every file.
	e.stop()
	none := newImgEnv(t, imgSetup{idp: e.idp, db: e.db, noBucket: true})
	entries, _ = none.export(t)
	if m := missingOf(t, entries); len(m) != 2 || m[0].Reason != export.ReasonNoBucket {
		t.Errorf("without a bucket missing = %+v", m)
	}
}

// An outage at the start is a 503; HEAD never touches the bucket.
func TestRunExportBucketDown(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	for _, images := range []int{0, 1} {
		if images > 0 {
			e.upload(t, e.human, testimage.PNG(4, 4, 1), http.StatusCreated)
		}
		e.fake.SetDown(true)
		r := e.send(t, "GET", "/export", e.human, nil, nil)
		r.wantProblem(t, http.StatusServiceUnavailable, "unavailable")
		if r.header.Get("Content-Disposition") != "" {
			t.Error("503 offers a download")
		}
		_, _, gets := e.fake.Counts()
		if r := e.send(t, "HEAD", "/export", e.human, nil, nil); r.code != http.StatusOK {
			t.Errorf("HEAD = %d", r.code)
		}
		if _, _, after := e.fake.Counts(); after != gets {
			t.Error("HEAD read the bucket")
		}
		e.fake.SetDown(false)
		e.export(t)
	}
	// A download cut short is listed, not sent as the file.
	e.fake.SetTruncate(true)
	entries, _ := e.export(t)
	if m := missingOf(t, entries); len(m) != 1 || m[0].Reason != export.ReasonUnreadable || len(entries) != 2 {
		t.Errorf("truncated download: missing = %+v, %d entries", m, len(entries))
	}
}

// A client that stops reading holds no database snapshot and one slot, until
// the write deadline aborts the download, which then does not read as complete.
func TestRunExportStalledClient(t *testing.T) {
	const idle = 3 * time.Second
	e := newImgEnv(t, imgSetup{opts: server.Options{ExportLimits: export.Limits{WriteIdleTimeout: idle}}})
	for seed := range uint64(2) {
		e.upload(t, e.human, testimage.PNG(1300, 1300, seed+1), http.StatusCreated)
	}
	resp, _ := e.stalled(t, "/export")
	if resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("stalled export: %v", resp)
	}
	busy := e.send(t, "GET", "/export", e.human, nil, nil)
	busy.wantProblem(t, http.StatusServiceUnavailable, "unavailable")
	if busy.header.Get("Retry-After") == "" {
		t.Error("503 without Retry-After")
	}
	other := e.otherToken()
	e.upload(t, other, testimage.PNG(4, 4, 9), http.StatusCreated)
	if r := e.send(t, "GET", "/export", other, nil, nil); r.code != http.StatusOK {
		t.Errorf("another user's export = %d", r.code)
	}

	// A truncating checkpoint succeeds only when no reader holds a snapshot.
	var blocked, log, done int
	if err := e.st.DB().QueryRowContext(t.Context(), `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&blocked, &log, &done); err != nil || blocked != 0 {
		t.Errorf("checkpoint blocked = %d, %v: the export holds a transaction", blocked, err)
	}

	time.Sleep(idle + 2*time.Second)
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Error("the cut download reads as complete")
	}
	e.export(t) // the slot is free
}

// However steadily a client reads, an export ends at its overall time limit.
func TestRunExportMaxDuration(t *testing.T) {
	const limit = 3 * time.Second
	e := newImgEnv(t, imgSetup{opts: server.Options{ExportLimits: export.Limits{MaxDuration: limit}}})
	for seed := range uint64(2) {
		e.upload(t, e.human, testimage.PNG(1300, 1300, seed+1), http.StatusCreated)
	}
	resp, _ := e.stalled(t, "/export")
	if resp == nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("stalled export: %v", resp)
	}
	time.Sleep(limit + 2*time.Second)
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Error("the cut download reads as complete")
	}
	e.export(t)
}
