// SPDX-License-Identifier: Apache-2.0

package web_test

import (
	"os"
	"os/exec"
	"testing"
)

// TestCodeBlocksScript runs static/code-blocks.js under Node against a minimal
// fake DOM, with the same Node requirement as TestReviewScriptKeys.
func TestCodeBlocksScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("QUIZZOTIC_REQUIRE_NODE") != "" {
			t.Fatal("node not installed but QUIZZOTIC_REQUIRE_NODE is set")
		}
		t.Skip("node not installed; skipping code-blocks.js tests")
	}
	out, err := exec.Command(node, "testdata/code_blocks.js", "static/code-blocks.js").CombinedOutput()
	t.Logf("\n%s", out)
	if err != nil {
		t.Fatalf("code-blocks.js tests failed: %v", err)
	}
}
