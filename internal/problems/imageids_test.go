// SPDX-License-Identifier: Apache-2.0

package problems

import "testing"

func TestWithoutImageIDs(t *testing.T) {
	const id = "0190a2b4-1c2d-7e3f-8a9b-0c1d2e3f4a5b"
	for _, scheme := range []string{"image:", "IMAGE:", `image\:`, "image&#58;", "image&#x3A;", "image&colon;"} {
		if got, want := withoutImageIDs("![alt]("+scheme+id+")"), "![alt]( )"; got != want {
			t.Errorf("%s: %q, want %q", scheme, got, want)
		}
	}
	for _, s := range []string{"an image: of a well-known thing", "![a](https://example.com/" + id + ".png)", "image:curve-one.png"} {
		if got := withoutImageIDs(s); got != s {
			t.Errorf("%q changed to %q", s, got)
		}
	}
}
