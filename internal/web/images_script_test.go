// SPDX-License-Identifier: Apache-2.0

package web

import (
	"os"
	"os/exec"
	"testing"
)

// The tests here run the pages' scripts in node against a minimal fake DOM
// (testdata, no packages needed). They are skipped when node is not installed,
// unless QUIZZOTIC_REQUIRE_NODE is set, as CI does: then a missing node fails
// them.
func runScriptTest(t *testing.T, args ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		if os.Getenv("QUIZZOTIC_REQUIRE_NODE") != "" {
			t.Fatal("node not installed but QUIZZOTIC_REQUIRE_NODE is set")
		}
		t.Skip("node not installed; skipping script tests")
	}
	out, err := exec.Command(node, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
}

func TestImagesScript(t *testing.T) {
	runScriptTest(t, "testdata/images.js", "static/images.js")
}

func TestImageUploadScript(t *testing.T) {
	runScriptTest(t, "testdata/image-upload.js", "static/image-upload.js")
}

func TestPreviewImagesScript(t *testing.T) {
	runScriptTest(t, "testdata/preview.js", "static/images.js", "static/problem-editor.js")
}
