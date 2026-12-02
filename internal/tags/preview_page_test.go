// SPDX-License-Identifier: Apache-2.0

package tags_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/platform"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/store/sqlite"
	"github.com/chan-labs/quizzotic/internal/tags"
)

// countingTx counts transactions, each of which is one dry-run preview or
// one read of the list.
type countingTx struct {
	tags.Transactor
	n int
}

func (c *countingTx) InTx(ctx context.Context, fn func(tags.Repos) error) error {
	c.n++
	return c.Transactor.InTx(ctx, fn)
}

// Listing 30 pending operations with a page of 10 runs 10 dry-run previews,
// not 30, and the next page runs the next 10.
func TestListOperationDetailsPreviewsOnlyThePage(t *testing.T) {
	ctx := t.Context()
	st, err := sqlite.Open(ctx, t.TempDir()+"/q.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	clock := domain.NewFakeClock(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	ids := domain.NewIDGenerator(clock)
	u := auth.User{ID: ids.New(), DisplayName: "A", Email: "a@example.com", CreatedAt: clock.Now()}
	if err := st.Users().Create(ctx, u); err != nil {
		t.Fatal(err)
	}
	tx := &countingTx{Transactor: store.TagsTx(st)}
	svc := tags.NewService(tx, clock, ids)
	agent := domain.Actor{Kind: domain.ActorAgent, UserID: u.ID, ClientID: "tagger"}
	for i := range 30 {
		slug := fmt.Sprintf("t%02d", i)
		if _, err := svc.Create(ctx, u.ID, tags.CreateInput{Slug: slug, Name: slug}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Propose(ctx, u.ID, agent, tags.ProposeInput{Kind: tags.OpRename,
			Payload: mustJSON(t, tags.RenameInput{Tag: slug, Name: ptr(slug + " renamed")})}); err != nil {
			t.Fatal(err)
		}
	}

	cursor := ""
	for page := range 3 {
		tx.n = 0
		list, next, err := svc.ListOperationDetails(ctx, u.ID, tags.OpProposed, platform.Page{Cursor: cursor, Limit: 10})
		if err != nil || len(list) != 10 {
			t.Fatalf("page %d = %d ops, %v", page, len(list), err)
		}
		for _, d := range list {
			if d.Preview == nil {
				t.Fatalf("page %d: %s has no preview", page, d.Operation.ID)
			}
		}
		// One transaction reads the page; one per operation previews it.
		if tx.n != 1+10 {
			t.Fatalf("page %d ran %d transactions, want 11 (1 read + 10 previews)", page, tx.n)
		}
		cursor = next
	}
	if cursor != "" {
		t.Fatalf("cursor after the last page = %q", cursor)
	}
}
