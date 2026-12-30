// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/problems"
)

// The bounds below are several times what the work takes under -race, and a
// fraction of what it took while the cost grew with the square of the input.
const slowRequest = 8 * time.Second

func (e *imgEnv) timed(t *testing.T, path string, body any) (reply, time.Duration) {
	t.Helper()
	start := time.Now()
	r := e.req(t, "POST", path, e.human, body, nil)
	return r, time.Since(start)
}

// storeProblem writes a problem past the service's checks, as an import does.
func (e *imgEnv) storeProblem(t *testing.T, prompt string) {
	t.Helper()
	owner := e.owner(t)
	ids := domain.NewIDGenerator(domain.SystemClock{})
	now := time.Now().UTC()
	actor := domain.Actor{Kind: domain.ActorHuman, UserID: owner}
	p := problems.Problem{ID: ids.New(), OwnerID: owner, Status: problems.StatusDraft, CurrentVersion: 1,
		CreatedBy: actor, CreatedAt: now, UpdatedAt: now}
	v := problems.Version{ProblemID: p.ID, Version: 1, Type: problems.TypeOpen, Prompt: prompt,
		Payload: json.RawMessage(`{"reference_answer":"r"}`), ChangeKind: problems.ChangeMajor, CreatedBy: actor, CreatedAt: now}
	if err := e.st.Problems().Create(t.Context(), owner, p, v); err != nil {
		t.Fatal(err)
	}
}

// distinctImages is Markdown of about size bytes, each image with its own
// destination, none of them uploaded.
func distinctImages(size int) string {
	var b strings.Builder
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "![a](image:%d) ", i)
	}
	return b.String()
}

func TestRunImagesSimilarManyImagesIsBounded(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	text := distinctImages(600 << 10)
	e.storeProblem(t, text)
	r, took := e.timed(t, "/problems/similar", map[string]any{"prompt": text})
	t.Logf("similar with many images: %v", took)
	if r.code != http.StatusOK || took > slowRequest {
		t.Errorf("similar = %d in %v", r.code, took)
	}
}

// The duplicate check must not pay for slow Markdown once per stored problem.
func TestRunImagesSimilarSlowCandidatesIsBounded(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	slow := "image: " + strings.Repeat("![a](", (64<<10)/5)
	for range 24 {
		e.storeProblem(t, slow)
	}
	r, took := e.timed(t, "/problems/similar", map[string]any{"prompt": "a"})
	t.Logf("similar over slow candidates: %v", took)
	if r.code != http.StatusOK || took > slowRequest {
		t.Errorf("similar = %d in %v", r.code, took)
	}
}

// Images nested in each other's alt text must not cost depth times size. So
// too for many images that share one long reference definition.
func TestRunImagesNestedAndSharedAreBounded(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	const depth = 600
	for name, c := range map[string]struct {
		prompt string
		want   int
	}{
		"nested": {strings.Repeat("![", depth) + strings.Repeat("x ", 450<<10) + strings.Repeat("](u)", depth), http.StatusCreated},
		"shared definition": {strings.Repeat("![a][d] ", 2000) + "\n\n[d]: https://example.com/" + strings.Repeat("u", 400<<10),
			http.StatusCreated},
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			r, took := e.timed(t, "/problems", openBody(c.prompt))
			runtime.ReadMemStats(&after)
			// The server runs in this process, so this includes the request
			// and its echo, a few times the body's size.
			mb := (after.TotalAlloc - before.TotalAlloc) >> 20
			t.Logf("%s: %v, %d MiB allocated", name, took, mb)
			if r.code != c.want || took > 2*slowRequest || mb > 400 {
				t.Errorf("create = %d in %v, %d MiB allocated", r.code, took, mb)
			}
		})
	}
}

// A 422 does not grow with the number of bad references.
func TestRunImagesManyBadReferencesAreCapped(t *testing.T) {
	e := newImgEnv(t, imgSetup{})
	r := e.req(t, "POST", "/problems", e.human, openBody(distinctImages(500<<10)), nil)
	p := r.wantProblem(t, http.StatusUnprocessableEntity, "validation")
	t.Logf("422 of %d bytes, %d errors", len(r.body), len(p.Errors))
	if len(r.body) > 8<<10 || len(p.Errors) != 21 || !strings.Contains(p.Errors[len(p.Errors)-1].Detail, "more image: references") {
		t.Errorf("422 of %d bytes with %d errors", len(r.body), len(p.Errors))
	}
}
