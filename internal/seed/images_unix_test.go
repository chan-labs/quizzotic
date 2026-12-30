// SPDX-License-Identifier: Apache-2.0

//go:build unix

package seed_test

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/chan-labs/quizzotic/internal/seed"
)

// A pipe is refused without waiting for something to write to it.
func TestImagePipeRefused(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "a.png"), 0o600); err != nil {
		t.Skip(err)
	}
	spec := filepath.Join(dir, "pack.yaml")
	if err := os.WriteFile(spec, []byte(picturePack), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := seed.Load(spec); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("load = %v", err)
	}
}
