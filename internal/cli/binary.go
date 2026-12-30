// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/chan-labs/quizzotic/internal/openapi"
)

// maxBufferedUpload bounds a --file read into memory because its size is not
// known in advance (stdin, a pipe). It is well above any server limit.
const maxBufferedUpload = 64 << 20

const octetStream = "application/octet-stream"

// uploadBody is the file sent as a binary request body.
type uploadBody struct {
	r     io.Reader
	size  int64
	close func()
}

// openUpload opens the --file argument. A regular file is streamed; stdin and
// pipes are read first, so that every request declares its length and the
// server can refuse an oversize one before it is sent.
func openUpload(path string, stdin io.Reader) (*uploadBody, error) {
	if path == "-" {
		return bufferUpload(stdin, func() {})
	}
	f, err := os.Open(path) //nolint:gosec // G304: path chosen by the local operator
	if err != nil {
		return nil, err
	}
	closeFile := func() { _ = f.Close() }
	fi, err := f.Stat()
	switch {
	case err != nil:
		closeFile()
		return nil, err
	case fi.IsDir():
		closeFile()
		return nil, fmt.Errorf("%s is a directory", path)
	case fi.Mode().IsRegular():
		return &uploadBody{r: f, size: fi.Size(), close: closeFile}, nil
	}
	defer closeFile()
	return bufferUpload(f, func() {})
}

func bufferUpload(r io.Reader, done func()) (*uploadBody, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBufferedUpload+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBufferedUpload {
		return nil, fmt.Errorf("the input is over %d bytes", maxBufferedUpload)
	}
	return &uploadBody{r: bytes.NewReader(data), size: int64(len(data)), close: done}, nil
}

// attach makes the file the body of req. Expect: 100-continue lets the server
// refuse it (too large, not signed in) before it is sent, so the answer is not
// lost to a broken connection.
func (u *uploadBody) attach(req *http.Request, mediaType string) {
	req.Header.Set("Content-Type", mediaType)
	req.ContentLength = u.size
	if u.size == 0 {
		req.Body = http.NoBody
		return
	}
	req.Body = io.NopCloser(u.r)
	req.Header.Set("Expect", "100-continue")
}

// uploadType is the Content-Type of a --file body. The server detects the type
// from the bytes, so the generic one is used when the operation takes it.
func uploadType(accepted []string) string {
	if slices.Contains(accepted, octetStream) {
		return octetStream
	}
	return accepted[0]
}

// bodyFlags names the flags that give an operation its request body.
func bodyFlags(op openapi.Operation) string {
	switch {
	case op.Upload != nil && op.Body != nil:
		return "--file, --data or --set"
	case op.Upload != nil:
		return "--file"
	}
	return "--data or --set"
}

// isTerminal reports whether w is a terminal: a character device other than
// the null device.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(fi, null)
}

// saveResponse writes a binary response to out, or to stdout when out is empty
// or "-". A file is replaced only once the whole response has arrived: a
// failure leaves what was there before, and no partial file.
func saveResponse(out string, resp *http.Response, accepted []string, env Env) error {
	got, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || !(slices.Contains(accepted, got) || slices.Contains(accepted, octetStream)) {
		// Such as a sign-in page from a proxy, which must not replace a file.
		return fmt.Errorf("the server answered with %q, not a file; check --server", resp.Header.Get("Content-Type"))
	}
	if out == "" || out == "-" {
		return copyResponse(env.Stdout, resp.Body)
	}
	fi, err := os.Stat(out)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return replaceFile(out, nil, resp.Body)
	case err != nil:
		return fmt.Errorf("--out: %w", err)
	case fi.IsDir():
		return fmt.Errorf("--out: %s is a directory", out)
	case !fi.Mode().IsRegular():
		// A device or pipe (/dev/stdout, a FIFO) is written to, not replaced.
		f, err := os.OpenFile(out, os.O_WRONLY, 0) //nolint:gosec // G304: path chosen by the local operator
		if err != nil {
			return fmt.Errorf("--out: %w", err)
		}
		defer func() { _ = f.Close() }()
		if env.IsTerminal(f) {
			return errors.New("--out: a binary file is not written to a terminal")
		}
		return copyResponse(f, resp.Body)
	}
	// Write through a symlink instead of replacing it.
	target, err := filepath.EvalSymlinks(out)
	if err != nil {
		return fmt.Errorf("--out: %w", err)
	}
	mode := fi.Mode().Perm()
	return replaceFile(target, &mode, resp.Body)
}

func copyResponse(w io.Writer, r io.Reader) error {
	if _, err := io.Copy(w, r); err != nil {
		return fmt.Errorf("downloading: %w", err)
	}
	return nil
}

// replaceFile writes r to a temporary file beside path and renames it over
// path. mode keeps the permissions of the file being replaced.
func replaceFile(path string, mode *os.FileMode, r io.Reader) (err error) {
	tmp := filepath.Join(filepath.Dir(path), ".quizzotic-"+rand.Text()+".part")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666) //nolint:gosec // G302, G304: an ordinary download, subject to the umask
	if err != nil {
		return fmt.Errorf("--out: %w", err)
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if mode != nil {
		if err := f.Chmod(*mode); err != nil {
			return fmt.Errorf("--out: %w", err)
		}
	}
	if err := copyResponse(f, r); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("--out: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("--out: %w", err)
	}
	return nil
}
