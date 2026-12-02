// SPDX-License-Identifier: Apache-2.0

package web_test

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/tags"
)

// TestTagOpsQueueWithManyPendingMerges times the queue page with 10 pending
// merges over a tag of 1500 problems, where each pending operation runs a
// dry-run preview, and logs the median of seven loads. It is a measurement,
// not a check (a bound tight enough to prove a speedup would be flaky on a
// loaded machine, and the setup is slow under -race), so it only runs when
// asked:
//
//	QUIZZOTIC_PERF=1 go test ./internal/web -run TagOpsQueueWithManyPendingMerges -v
func TestTagOpsQueueWithManyPendingMerges(t *testing.T) {
	if os.Getenv("QUIZZOTIC_PERF") == "" {
		t.Skip("set QUIZZOTIC_PERF=1 to time the queue page")
	}
	e := newProbEnv(t)
	e.tag("big")
	for i := range 1500 {
		e.problem(fmt.Sprintf("Question %d?", i), "big")
	}
	for i := range 10 {
		slug := fmt.Sprintf("dest-%d", i)
		e.tag(slug)
		e.agentPropose(tags.OpMerge, map[string]any{"sources": []string{"big"}, "target": slug})
	}
	var times []time.Duration
	for range 7 {
		start := time.Now()
		rec := e.do("GET", "/tag-operations", nil, false)
		times = append(times, time.Since(start))
		if rec.Code != http.StatusOK {
			t.Fatalf("queue = %d", rec.Code)
		}
	}
	slices.Sort(times)
	median := times[len(times)/2]
	t.Logf("queue handler, 10 pending merges over 1500 problems: median %v (min %v, max %v)", median, times[0], times[len(times)-1])
}
