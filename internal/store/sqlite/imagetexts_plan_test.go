// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// Image collection reads an owner's versions in pages. Each page must continue
// from an index: sorting what is left would make the whole read quadratic.
func TestListImageTextsDoesNotSort(t *testing.T) {
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	args := imageTextsArgs(domain.Nil, domain.Nil, 0, 20)
	rows, err := s.db.QueryContext(t.Context(), `EXPLAIN QUERY PLAN `+imageTextsQuery, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	if strings.Contains(plan, "TEMP B-TREE") || !strings.Contains(plan, "INDEX problems_owner (owner_id=? AND deleted_at=? AND id>?)") {
		t.Errorf("plan:\n%s", plan)
	}
}
