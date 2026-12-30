// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/server"
)

// eventually waits for the server's background job.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// imageState is the state of the author's image row, or "" when it is gone.
func (e *imgEnv) imageState(t *testing.T, id string) images.State {
	t.Helper()
	parsed, err := domain.ParseID(id)
	if err != nil {
		t.Fatal(err)
	}
	img, err := e.st.Images().Get(t.Context(), e.owner(t), parsed)
	if errors.Is(err, images.ErrNotFound) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return img.State
}

// passed waits until a whole collection run has happened since the call: each
// of two rows already being deleted, added one after the other, has to go.
func (e *imgEnv) passed(t *testing.T) {
	t.Helper()
	ids := domain.NewIDGenerator(domain.SystemClock{})
	for range 2 {
		owner, now := e.owner(t), time.Now().UTC().Truncate(time.Millisecond)
		id := ids.New()
		if err := e.st.Images().Insert(t.Context(), owner, images.Image{
			ID: id, OwnerID: owner, SHA256: strings.Repeat("f", 64), MediaType: "image/png", Bytes: 1,
			Width: 1, Height: 1, Frames: 1, State: images.StateDeleting, UnreferencedSince: now,
			CreatedBy: domain.Actor{Kind: domain.ActorHuman, UserID: owner}, CreatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		eventually(t, "a collection run", func() bool { return e.imageState(t, id.String()) == "" })
	}
}

// The job that server.Run starts deletes an image that nothing has referenced
// for 72 hours, keeps the ones in use, and retries a delete the bucket failed.
func TestRunCollectsUnusedImages(t *testing.T) {
	clock := domain.NewFakeClock(time.Now())
	e := newImgEnv(t, imgSetup{opts: server.Options{
		ImageCollectionInterval: 20 * time.Millisecond, ImageCollectionClock: clock}})
	unused, used, unrecorded := e.newImage(t, e.human, 1), e.newImage(t, e.human, 2), e.newImage(t, e.human, 3)
	md := func(id string) string { return "![a curve](image:" + id + ")" }
	e.create(t, e.human, refMCQ(md(used), ""))
	old := e.create(t, e.human, refOpen("q", md(unrecorded)))
	// As a version written before references were recorded.
	if _, err := e.st.DB().ExecContext(t.Context(), `DELETE FROM image_refs WHERE problem_id = ?`, old.ID.String()); err != nil {
		t.Fatal(err)
	}
	present := func(id string) bool {
		_, ok := e.fake.Object(e.key(t, id))
		return ok
	}
	content := func(id string) int { return e.send(t, "GET", "/images/"+id+"/content", e.human, nil, nil).code }

	clock.Advance(images.UnreferencedGrace - time.Minute)
	e.passed(t)
	for _, id := range []string{unused, used, unrecorded} {
		if e.imageState(t, id) != images.StateReady || !present(id) || content(id) != http.StatusOK {
			t.Fatalf("image %s was collected before 72 hours", id)
		}
	}

	clock.Advance(2 * time.Minute)
	eventually(t, "the unused image to go", func() bool { return e.imageState(t, unused) == "" })
	e.passed(t)
	if present(unused) || content(unused) != http.StatusNotFound {
		t.Errorf("the collected image is still there")
	}
	for _, id := range []string{used, unrecorded} {
		if e.imageState(t, id) != images.StateReady || !present(id) || content(id) != http.StatusOK {
			t.Errorf("image %s in use was collected", id)
		}
	}
	if got := e.refs(t, old.ID); len(got) != 1 || got[0] != "1:"+unrecorded {
		t.Errorf("the missing reference was not recorded: %v", got)
	}

	// A delete that fails leaves the row, and the next run finishes it.
	stuck := e.newImage(t, e.human, 4)
	e.fake.SetDown(true)
	clock.Advance(images.UnreferencedGrace + time.Hour)
	eventually(t, "the image to be marked", func() bool { return e.imageState(t, stuck) == images.StateDeleting })
	eventually(t, "the failure to be logged", func() bool { return strings.Contains(e.logs.String(), "image collection failed") })
	if !present(stuck) || e.imageState(t, stuck) != images.StateDeleting {
		t.Fatal("the row or file went although the bucket was down")
	}
	e.fake.SetDown(false)
	eventually(t, "the retry", func() bool { return e.imageState(t, stuck) == "" })
	if present(stuck) {
		t.Error("the retried file is still in the bucket")
	}

	if logs := e.logs.String(); !strings.Contains(logs, `msg="image collection"`) {
		t.Errorf("no counts were logged:\n%s", logs)
	} else {
		for _, id := range []string{unused, stuck} {
			if strings.Contains(logs, e.key(t, id)) {
				t.Errorf("an object key was logged:\n%s", logs)
			}
		}
	}
}

// Without a bucket collection pauses: rows stay, even old and unused ones.
func TestRunCollectionPausesWithoutBucket(t *testing.T) {
	clock := domain.NewFakeClock(time.Now())
	db := filepath.Join(t.TempDir(), "q.db")
	first := newImgEnv(t, imgSetup{db: db})
	id := first.newImage(t, first.human, 1)
	first.stop()

	clock.Advance(10 * images.UnreferencedGrace)
	e := newImgEnv(t, imgSetup{db: db, idp: first.idp, fake: first.fake, noBucket: true,
		opts: server.Options{ImageCollectionInterval: 5 * time.Millisecond, ImageCollectionClock: clock}})
	time.Sleep(200 * time.Millisecond)
	if got := e.imageState(t, id); got != images.StateReady {
		t.Errorf("state = %q, want ready", got)
	}
}
