// SPDX-License-Identifier: Apache-2.0

package seed

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/markdown"
	"github.com/chan-labs/quizzotic/internal/problems"
)

// Seed Markdown names an image file next to the YAML, ![alt](image:name.jpg).
// Seeding uploads the file and stores image:<image id> in its place. What
// follows image: is a file name unless it is an image ID.

// maxFileBytes is the most that is kept of one image file: no server accepts
// a larger one (images.max_bytes is at most this).
const maxFileBytes = config.MaxImageBytes

// oversize stands for the hash of a file over maxFileBytes, which is not read
// to its end.
const oversize = "oversize"

// ErrImages says that the images a file needs cannot be uploaded. Nothing of
// the file was applied.
var ErrImages = errors.New("seed: the images cannot be uploaded")

// Uploader stores an image file as actor's. images.Service implements it.
type Uploader interface {
	Upload(ctx context.Context, actor domain.Actor, data []byte) (images.Image, bool, error)
}

// opener opens one image file of a seed file's folder for reading. It refuses
// a name that leaves the folder and anything but a regular file.
type opener func(name string) (io.ReadCloser, error)

var errNotRegular = errors.New("is not a regular file")

// dirFiles opens files under dir. os.Root refuses a name that leaves it,
// through ".." or through a symlink.
func dirFiles(dir string) opener {
	return func(name string) (io.ReadCloser, error) {
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		// Looked at before opening, so that a device is never opened.
		if err := regular(root.Stat(name)); err != nil {
			return nil, err
		}
		// Non-blocking: should a pipe take the file's place, opening it must
		// not wait for a writer.
		f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		if err := regular(f.Stat()); err != nil {
			_ = f.Close()
			return nil, err
		}
		return f, nil
	}
}

func regular(fi fs.FileInfo, err error) error {
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errNotRegular
	}
	return nil
}

// embedFiles opens files under dir of fsys.
func embedFiles(fsys fs.FS, dir string) opener {
	return func(name string) (io.ReadCloser, error) {
		if !fs.ValidPath(name) {
			return nil, errors.New("leaves the seed file's folder")
		}
		p := path.Join(dir, name)
		if err := regular(fs.Stat(fsys, p)); err != nil {
			return nil, err
		}
		return fsys.Open(p)
	}
}

// fileImage is what a destination names when it is a file.
func fileImage(d markdown.Destination) (string, bool) {
	ref, ok := d.Reference()
	if !ok || ref == "" {
		return "", false
	}
	if _, err := domain.ParseID(ref); err == nil {
		return "", false
	}
	return ref, true
}

// referenceAnswer is the Markdown an open problem's payload holds.
func referenceAnswer(p Problem) (map[string]any, string) {
	if p.Type != problems.TypeOpen {
		return nil, ""
	}
	m, _ := p.Payload.(map[string]any)
	s, _ := m["reference_answer"].(string)
	return m, s
}

// imageFiles lists the files a problem's Markdown names, sorted. blank is one
// of them that is shown without alt text, or "".
func imageFiles(p Problem) (names []string, blank string) {
	_, answer := referenceAnswer(p)
	for _, text := range []string{p.Prompt, p.Explanation, answer} {
		for _, d := range markdown.Parse(text).Destinations {
			if name, ok := fileImage(d); ok {
				names = append(names, name)
				if d.BlankAlt {
					blank = cmp.Or(blank, name)
				}
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names), blank
}

// readImages hashes every file the problems name, without holding any of them,
// so that a missing one fails the load and a changed one changes its
// problem's digest.
func (f *File) readImages(open opener) error {
	f.open, f.sums = open, map[string]string{}
	var errs []string
	for i, p := range f.Problems {
		names, blank := imageFiles(p)
		if blank != "" {
			errs = append(errs, fmt.Sprintf("problems[%d]: image %q needs alt text", i, blank))
		}
		for _, name := range names {
			if _, ok := f.sums[name]; ok {
				continue
			}
			sum, err := hashFile(open, name)
			if err != nil {
				errs = append(errs, fmt.Sprintf("problems[%d]: image file %q: %v", i, name, err))
				continue
			}
			f.sums[name] = sum
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("seed: invalid file:\n  %s", strings.Join(errs, "\n  "))
	}
	return nil
}

func hashFile(open opener, name string) (string, error) {
	r, err := open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return "", err
	}
	if n > maxFileBytes {
		return oversize, nil
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// problemDigest is the digest of a problem and, when it names image files, of
// their bytes. Without files it is the digest of the problem alone, as it was
// before seed files could name any.
func (f *File) problemDigest(p Problem) (string, []string, error) {
	names, _ := imageFiles(p)
	if len(names) == 0 {
		dig, err := digest(p)
		return dig, nil, err
	}
	sums := make(map[string]string, len(names))
	for _, n := range names {
		sum, ok := f.sums[n]
		if !ok {
			return "", nil, fmt.Errorf("image file %q: image files are only read from a seed file on disk or a built-in pack", n)
		}
		sums[n] = sum
	}
	dig, err := digest(struct {
		Problem Problem           `json:"problem"`
		Files   map[string]string `json:"files"`
	}{p, sums})
	return dig, names, err
}

// upload reads one file again and uploads it.
func (f *File) upload(ctx context.Context, up Uploader, actor domain.Actor, name string) (domain.ID, error) {
	fail := func(err error) (domain.ID, error) {
		if ctx.Err() != nil {
			return domain.Nil, ctx.Err()
		}
		return domain.Nil, fmt.Errorf("%w: %q: %w", ErrImages, name, err)
	}
	if up == nil {
		return fail(errors.New("no image storage is configured"))
	}
	r, err := f.open(name)
	if err != nil {
		return domain.Nil, fmt.Errorf("image file %q: %w", name, err)
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(io.LimitReader(r, maxFileBytes+1))
	if err != nil {
		return domain.Nil, fmt.Errorf("image file %q: %w", name, err)
	}
	if len(data) > maxFileBytes {
		return fail(fmt.Errorf("over the limit of %d bytes", maxFileBytes))
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != f.sums[name] {
		return domain.Nil, fmt.Errorf("image file %q changed while it was being seeded", name)
	}
	img, _, err := up.Upload(ctx, actor, data)
	if err != nil {
		return fail(err)
	}
	return img.ID, nil
}

// withImageIDs returns p with each file name in its Markdown replaced by the
// image's ID. p is not changed.
func withImageIDs(p Problem, ids map[string]domain.ID) (Problem, error) {
	var err error
	if p.Prompt, err = rewrite(p.Prompt, ids); err != nil {
		return p, err
	}
	if p.Explanation, err = rewrite(p.Explanation, ids); err != nil {
		return p, err
	}
	m, answer := referenceAnswer(p)
	out, err := rewrite(answer, ids)
	if err != nil || out == answer {
		return p, err
	}
	m = maps.Clone(m)
	m["reference_answer"] = out
	p.Payload = m
	return p, nil
}

// rewrite replaces, in one pass, exactly the image destinations that name a
// file; the same words in a code block or a link stay.
func rewrite(text string, ids map[string]domain.ID) (string, error) {
	dests := markdown.Parse(text).Destinations
	slices.SortFunc(dests, func(a, b markdown.Destination) int { return cmp.Compare(a.Offset, b.Offset) })
	var out strings.Builder
	done := 0
	for _, d := range dests {
		name, ok := fileImage(d)
		if !ok {
			continue
		}
		id, ok := ids[name]
		if !ok || d.Offset < done {
			return "", fmt.Errorf("image %q: cannot put its ID in the text; write it as ![alt](image:%s) on a line of its own", name, name)
		}
		out.WriteString(text[done:d.Offset])
		out.WriteString(markdown.ImageScheme)
		out.WriteString(id.String())
		done = d.Offset + len(d.Raw)
	}
	if done == 0 {
		return text, nil
	}
	out.WriteString(text[done:])
	return out.String(), nil
}
