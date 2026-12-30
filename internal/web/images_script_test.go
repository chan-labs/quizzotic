// SPDX-License-Identifier: Apache-2.0

package web

import (
	"os"
	"os/exec"
	"testing"
)

// TestImagesScript runs static/images.js in node against a minimal fake DOM
// (testdata/images.js, no packages needed). It is skipped when node is not
// installed, unless QUIZZOTIC_REQUIRE_NODE is set, as CI does: then a missing
// node fails the test.
func TestImagesScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("QUIZZOTIC_REQUIRE_NODE") != "" {
			t.Fatal("node not installed but QUIZZOTIC_REQUIRE_NODE is set")
		}
		t.Skip("node not installed; skipping images.js tests")
	}
	out, err := exec.Command(node, "testdata/images.js", "static/images.js").CombinedOutput()
	if err != nil {
		t.Fatalf("images.js: %v\n%s", err, out)
	}
}
