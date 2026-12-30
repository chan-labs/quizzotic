// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/cli"
)

// download runs "images content" against h and returns the exit code, stdout
// and stderr.
func download(t *testing.T, h http.HandlerFunc, terminal bool, args ...string) (int, string, string) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	var out, errOut bytes.Buffer
	code := cli.Run(t.Context(), append([]string{"images", "content", "x", "--server", srv.URL}, args...), cli.Env{
		Stdout: &out, Stderr: &errOut,
		IsTerminal: func(w io.Writer) bool { return terminal && w == &out },
		Getenv:     func(string) string { return "t" },
	})
	return code, out.String(), errOut.String()
}

func serveFile(contentType, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = io.WriteString(w, body)
	}
}

func TestBinaryNeverGoesToATerminal(t *testing.T) {
	asked := false
	h := func(http.ResponseWriter, *http.Request) { asked = true }
	for _, args := range [][]string{nil, {"--out", "-"}} {
		code, out, errOut := download(t, h, true, args...)
		if code != 2 || out != "" || !strings.Contains(errOut, "--out <path>") {
			t.Errorf("%v: exit %d, %q %q", args, code, out, errOut)
		}
	}
	if asked {
		t.Error("the request was made")
	}
	if code, _, errOut := download(t, h, false, "--output", "table"); code != 2 || !strings.Contains(errOut, "returns a file") {
		t.Errorf("--output table: exit %d, %q", code, errOut)
	}
}

// A download that fails leaves the existing file, and no partial one.
func TestFailedDownloadKeepsTheExistingFile(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"cut short": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "partial")
		},
		"chunked and aborted": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			_, _ = io.WriteString(w, "partial")
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		},
		"a web page":  serveFile("text/html", "<p>sign in</p>"),
		"not found":   http.NotFound,
		"no new copy": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotModified) },
	} {
		for _, existing := range []bool{true, false} {
			dir := t.TempDir()
			dst := filepath.Join(dir, "a.png")
			if existing {
				if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			code, _, errOut := download(t, h, false, "--out", dst)
			if code != 1 || errOut == "" {
				t.Errorf("%s: exit %d, %q", name, code, errOut)
			}
			entries, _ := os.ReadDir(dir)
			got, _ := os.ReadFile(dst)
			if existing && (len(entries) != 1 || string(got) != "old") || !existing && len(entries) != 0 {
				t.Errorf("%s, existing %v: %v, file %q", name, existing, entries, got)
			}
		}
	}
}

// Replacing a file keeps its permissions, a symlink is written through and a
// device is written to rather than replaced.
func TestDownloadReplacesAFile(t *testing.T) {
	dir := t.TempDir()
	dst, link := filepath.Join(dir, "a.png"), filepath.Join(dir, "link.png")
	if err := os.WriteFile(dst, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dst, link); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	h := serveFile("image/png", "new")
	if code, _, errOut := download(t, h, false, "--out", link); code != 0 {
		t.Fatalf("exit %d, %q", code, errOut)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "new" {
		t.Fatalf("file = %q (%v)", got, err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink was replaced: %v (%v)", fi, err)
	}
	if fi, err := os.Stat(dst); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v (%v)", fi.Mode(), err)
	}
	if code, _, errOut := download(t, h, false, "--out", os.DevNull); code != 0 {
		t.Errorf("--out %s: exit %d, %q", os.DevNull, code, errOut)
	}
	if code, _, errOut := download(t, h, false, "--out", dir); code != 1 || !strings.Contains(errOut, "is a directory") {
		t.Errorf("--out <dir>: exit %d, %q", code, errOut)
	}
}
