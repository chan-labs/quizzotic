// SPDX-License-Identifier: Apache-2.0

package tags_test

import (
	"slices"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/tags"
)

// A merge preview computes its after-counts from the problems it already
// read. They must equal what a fresh read of the tags finds once the merge
// has really run: for problems on several sources, on source and target,
// archived ones and deleted ones.
func TestMergePreviewCountsMatchAppliedState(t *testing.T) {
	f := newSplitFx(t)
	a, b, c, target := f.tag("a"), f.tag("b"), f.tag("c"), f.tag("target")
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	f.problem(a.ID)
	f.problem(b.ID)
	f.problem(a.ID, b.ID)       // on two sources
	f.problem(a.ID, target.ID)  // on source and target
	f.problem(b.ID, c.ID, a.ID) // on every source
	f.problem(target.ID)        // target only
	f.problem(target.ID, c.ID)  // target and a source
	archived := f.problem(a.ID, target.ID)
	if err := f.st.Problems().SetStatus(f.ctx, f.owner, archived, problems.StatusArchived, now); err != nil {
		t.Fatal(err)
	}
	deleted := f.problem(b.ID, target.ID)
	if err := f.st.Problems().SoftDelete(f.ctx, f.owner, deleted, now); err != nil {
		t.Fatal(err)
	}
	deletedSrc := f.problem(c.ID)
	if err := f.st.Problems().SoftDelete(f.ctx, f.owner, deletedSrc, now); err != nil {
		t.Fatal(err)
	}

	d, err := f.svc.Propose(f.ctx, f.owner, f.agent(), tags.ProposeInput{
		Kind: tags.OpMerge, Payload: mustJSON(t, tags.MergeInput{Sources: []string{"a", "b", "c"}, Target: "target"})})
	if err != nil || d.Preview == nil {
		t.Fatalf("propose = %+v, %v", d, err)
	}
	got, err := f.svc.GetOperation(f.ctx, f.owner, d.Operation.ID)
	if err != nil || got.Preview == nil {
		t.Fatalf("get = %+v, %v", got, err)
	}
	applied, err := f.svc.ApplyOperation(f.ctx, f.owner, f.actor, d.Operation.ID)
	if err != nil || applied.Result == nil {
		t.Fatalf("apply = %+v, %v", applied, err)
	}

	// The oracle: read every tag again after the merge.
	for _, eff := range [][]tags.TagEffect{d.Preview.Tags, got.Preview.Tags, applied.Result.Tags} {
		if len(eff) != 4 {
			t.Fatalf("effect tags = %+v", eff)
		}
		for _, te := range eff {
			ids, err := f.st.Tags().ProblemIDs(f.ctx, f.owner, te.ID, domain.Nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			if te.ProblemsAfter != len(ids) {
				t.Errorf("%s: after = %d, a fresh read finds %d", te.Slug, te.ProblemsAfter, len(ids))
			}
		}
	}
	if !slices.Equal(d.Preview.AffectedProblems, applied.Result.AffectedProblems) {
		t.Errorf("affected differ: preview %v, applied %v", d.Preview.AffectedProblems, applied.Result.AffectedProblems)
	}
	// Deleted problems count nowhere; the archived one counts.
	want := map[string][2]int{"a": {5, 0}, "b": {3, 0}, "c": {2, 0}, "target": {4, 8}}
	for _, te := range d.Preview.Tags {
		if w := want[te.Slug]; [2]int{te.ProblemsBefore, te.ProblemsAfter} != w {
			t.Errorf("%s before/after = %d/%d, want %v", te.Slug, te.ProblemsBefore, te.ProblemsAfter, w)
		}
	}
	if len(d.Preview.AffectedProblems) != 7 {
		t.Errorf("affected = %d, want 7", len(d.Preview.AffectedProblems))
	}
}
