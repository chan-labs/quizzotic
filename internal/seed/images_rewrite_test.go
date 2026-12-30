// SPDX-License-Identifier: Apache-2.0

package seed

import (
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// Only the images that name files are rewritten, however their names overlap
// and wherever else the same words stand.
func TestRewrite(t *testing.T) {
	g := domain.NewIDGenerator(domain.SystemClock{})
	a, ab, kept := g.New(), g.New(), g.New()
	ids := map[string]domain.ID{"a": a, "ab": ab, "a b.png": ab}
	in := "`image:a` [link](image:a) ![one](image:ab) ![two](image:a \"image:a\")\n" +
		"```\n![x](image:a)\n```\n![three][r] ![again][r] ![four](<image:a b.png>) ![old](image:" + kept.String() + ")\n\n[r]: image&#58;a\n"
	want := "`image:a` [link](image:a) ![one](image:" + ab.String() + ") ![two](image:" + a.String() + " \"image:a\")\n" +
		"```\n![x](image:a)\n```\n![three][r] ![again][r] ![four](<image:" + ab.String() + ">) ![old](image:" + kept.String() + ")\n\n[r]: image:" + a.String() + "\n"
	got, err := rewrite(in, ids)
	if err != nil || got != want {
		t.Errorf("rewrite = %v\n%s\nwant\n%s", err, got, want)
	}
	if strings.Count(got, a.String()) != 2 {
		t.Error("a was not put where it is named")
	}
}
