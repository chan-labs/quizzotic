// SPDX-License-Identifier: Apache-2.0

package markdown_test

import (
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/markdown"
)

// A text full of images that are not fetched costs little more than its own
// size: none of them gets a buffer of its own.
func TestRenderManyUnfetchedImagesAllocations(t *testing.T) {
	const n = 20000
	for name, one := range map[string]string{
		"external": "![a](https://example.com/x.png) ",
		"missing":  "![a](image:nope) ",
	} {
		t.Run(name, func(t *testing.T) {
			src := []byte(strings.Repeat(one, n))
			missing := func(string) (markdown.Image, bool) { return markdown.Image{}, false }
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			if err := markdown.Render(src, io.Discard, missing); err != nil {
				t.Fatal(err)
			}
			runtime.ReadMemStats(&after)
			// A 4 KiB buffer each would be over 4,096 bytes an image.
			if each := (after.TotalAlloc - before.TotalAlloc) / n; each > 2500 {
				t.Errorf("%d bytes allocated for each image", each)
			}
		})
	}
}
