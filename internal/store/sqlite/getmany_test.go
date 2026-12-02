// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"fmt"
	"testing"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/problems"
	"github.com/chan-labs/quizzotic/internal/quizzes"
	"github.com/chan-labs/quizzotic/internal/store"
)

// liveIDs returns the owner's problem IDs, ordered by ID.
func liveIDs(tb testing.TB, s *Store, owner domain.ID) []domain.ID {
	tb.Helper()
	ps, err := s.Problems().List(tb.Context(), owner, problems.ListFilter{})
	if err != nil {
		tb.Fatal(err)
	}
	out := make([]domain.ID, len(ps))
	for i, p := range ps {
		out[i] = p.ID
	}
	return out
}

func quizService(s *Store) *quizzes.Service {
	clock := domain.SystemClock{}
	ids := domain.NewIDGenerator(clock)
	ps := problems.NewService(s.Problems(), store.ProblemsTx(s), clock, ids)
	return quizzes.NewService(store.QuizzesTx(s), ps, clock, ids)
}

func TestGetManyIsOneStatement(t *testing.T) {
	s, owner := seedReview(t, 500, 0)
	want := liveIDs(t, s, owner)
	cs, c := counted(s)

	got, err := cs.Problems().GetMany(t.Context(), owner, want)
	if err != nil || len(got) != 500 {
		t.Fatalf("GetMany = %d rows, err %v", len(got), err)
	}
	if n := c.n.Load(); n != 1 {
		t.Errorf("GetMany(500 ids) issued %d statements, want 1", n)
	}
	c.n.Store(0)
	cur, err := cs.Problems().GetManyCurrent(t.Context(), owner, want)
	if err != nil || len(cur) != 500 {
		t.Fatalf("GetManyCurrent = %d rows, err %v", len(cur), err)
	}
	if n := c.n.Load(); n != 1 {
		t.Errorf("GetManyCurrent(500 ids) issued %d statements, want 1", n)
	}
}

// TestQuizCreateQueriesDoNotGrowWithItems proves a 500-item quiz costs the
// same number of statements as a 5-item one: the item check is one lookup.
func TestQuizCreateQueriesDoNotGrowWithItems(t *testing.T) {
	s, owner := seedReview(t, 500, 0)
	all := liveIDs(t, s, owner)
	cs, c := counted(s)
	qs := quizService(cs)
	actor := domain.Actor{Kind: domain.ActorHuman, UserID: owner}

	create := func(n int) int64 {
		t.Helper()
		refs := make([]string, n)
		for i := range refs {
			refs[i] = all[i].String()
		}
		c.n.Store(0)
		q, err := qs.Create(t.Context(), actor, quizzes.CreateInput{Title: fmt.Sprintf("quiz of %d", n), ProblemIDs: refs})
		if err != nil || len(q.Items) != n {
			t.Fatalf("Create(%d items) = %d items, err %v", n, len(q.Items), err)
		}
		return c.n.Load()
	}
	small, large := create(5), create(500)
	if small != large {
		t.Errorf("statements for 5 items = %d, for 500 items = %d, want equal", small, large)
	}
}

func BenchmarkQuizCreate500(b *testing.B) {
	s, owner := seedReview(b, 500, 0)
	all := liveIDs(b, s, owner)
	qs := quizService(s)
	actor := domain.Actor{Kind: domain.ActorHuman, UserID: owner}
	refs := make([]string, len(all))
	for i, id := range all {
		refs[i] = id.String()
	}
	b.ResetTimer()
	for range b.N {
		if _, err := qs.Create(b.Context(), actor, quizzes.CreateInput{Title: "bench", ProblemIDs: refs}); err != nil {
			b.Fatal(err)
		}
	}
}
