// SPDX-License-Identifier: Apache-2.0

package seed_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/images"
	"github.com/chan-labs/quizzotic/internal/seed"
	"github.com/chan-labs/quizzotic/internal/seedrun"
)

// uploads stands in for images.Service. It gives each upload an ID
// without storing a row, so the problems service refuses the reference.
type uploads struct {
	err  error
	n    int
	then func()
}

func (u *uploads) Upload(_ context.Context, _ domain.Actor, data []byte) (images.Image, bool, error) {
	u.n++
	if u.then != nil {
		u.then()
	}
	if u.err != nil {
		return images.Image{}, false, u.err
	}
	return images.Image{ID: domain.NewIDGenerator(domain.SystemClock{}).New()}, true, nil
}

func loadPack(t *testing.T, yaml string, files map[string]string) (*seed.File, string) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	spec := filepath.Join(dir, "pack.yaml")
	if err := os.WriteFile(spec, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := seed.Load(spec)
	if err != nil {
		t.Fatal(err)
	}
	return f, dir
}

const picturePack = `
version: 1
tags:
  - {key: t, name: Pictures}
problems:
  - key: p
    type: open
    prompt: "Write ` + "`![x](image:a.png)`" + `, not [this](image:a.png): ![x](image:a.png)"
    payload: {reference_answer: a}
`

// Nothing of a file is applied when an upload fails, when the transaction
// refuses an uploaded image, or when a picture changes under the run.
func TestImagesAllOrNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		up     *uploads
		change bool
		want   string
	}{
		"upload fails":        {up: &uploads{err: errors.New("no room")}, want: "no room"},
		"no uploader":         {want: "no image storage"},
		"the reference fails": {up: &uploads{}, want: "is not one of your uploaded images"},
		"the file changed":    {up: &uploads{}, change: true, want: "changed while it was being seeded"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			f, dir := loadPack(t, picturePack, map[string]string{"a.png": "one"})
			if tc.change {
				if err := os.WriteFile(filepath.Join(dir, "a.png"), []byte("two"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var opts []seedrun.Option
			if tc.up != nil {
				opts = append(opts, seedrun.WithImages(tc.up))
			}
			_, err := seedrun.ApplyFile(t.Context(), e.st, e.owner, f, opts...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("apply = %v, want %q", err, tc.want)
			}
			if r := e.rows(); r["problems"] != 0 || r["tags"] != 0 {
				t.Errorf("rows = %v", r)
			}
		})
	}
}

// A file read with Parse has no folder, so it cannot name pictures.
func TestImagesNeedAFolder(t *testing.T) {
	e := newEnv(t)
	_, err := seedrun.ApplyFile(t.Context(), e.st, e.owner, parse(t, picturePack), seedrun.WithImages(&uploads{}))
	if err == nil || !strings.Contains(err.Error(), "seed file on disk") {
		t.Errorf("apply = %v", err)
	}
}

func TestImageNeedsAltText(t *testing.T) {
	dir := t.TempDir()
	spec := filepath.Join(dir, "pack.yaml")
	writeFile := func(name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("a.png", "x")
	writeFile("pack.yaml", strings.ReplaceAll(picturePack, "![x]", "![]"))
	if _, err := seed.Load(spec); err == nil || !strings.Contains(err.Error(), "needs alt text") {
		t.Errorf("load = %v", err)
	}
}
