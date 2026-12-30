// SPDX-License-Identifier: Apache-2.0

package admin

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/store/driver"
	"github.com/chan-labs/quizzotic/internal/store/storetest"
	"github.com/chan-labs/quizzotic/internal/testsupport/fakebucket"
)

// bucketEnv points QUIZZOTIC_IMAGES_* at a fake bucket, as an operator using
// --storage-url does.
func bucketEnv(t *testing.T, f *fakebucket.Fake, prefix string) {
	t.Helper()
	o := f.Options()
	for k, v := range map[string]string{
		"BUCKET": o.Bucket, "ENDPOINT": o.Endpoint, "REGION": o.Region, "PREFIX": prefix,
		"ACCESS_KEY_ID": o.AccessKeyID, "SECRET_ACCESS_KEY": o.SecretAccessKey,
	} {
		t.Setenv("QUIZZOTIC_IMAGES_"+k, v)
	}
}

func TestExportAndImportImages(t *testing.T) {
	dir := t.TempDir()
	url := func(name string) string { return "sqlite://" + filepath.Join(dir, name) }
	from := fakebucket.Start(t)

	st, err := driver.Open(t.Context(), url("src.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	fx := storetest.RichFixture(t, st)
	files := storetest.NewMemoryBucket()
	imgs := storetest.AddExportImages(t, st, files, fx)
	_ = st.Close()
	put := func(f *fakebucket.Fake, prefix string) {
		t.Helper()
		o := f.Options()
		o.Prefix = prefix
		b, err := bucket.New(o)
		if err != nil {
			t.Fatal(err)
		}
		for _, img := range imgs {
			if err := b.Put(t.Context(), img.Key(), files.Objects[img.Key()], string(img.MediaType)); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(from, "")
	bucketEnv(t, from, "")
	export := func(out string) (int, string) {
		code, _, errs := run(t, "export", "--storage-url", url("src.db"), "--user", fx.Owner.String(), "--out", out)
		return code, errs
	}

	full := filepath.Join(dir, "full.zip")
	if code, errs := export(full); code != 0 {
		t.Fatalf("export: %d %s", code, errs)
	}
	archive, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(storetest.ArchiveEntries(t, archive)); n != 5 {
		t.Fatalf("%d entries, want 5", n)
	}

	// An outage fails at once and leaves the earlier backup alone.
	from.SetDown(true)
	if code, errs := export(full); code != 1 || !strings.Contains(errs, "unavailable") || strings.Contains(errs, "test-secret") {
		t.Errorf("export during an outage: %d %q", code, errs)
	}
	from.SetDown(false)
	if after, _ := os.ReadFile(full); !bytes.Equal(after, archive) {
		t.Error("a failed export replaced the earlier backup")
	}

	// A failure after writing has begun leaves the earlier backup, and nothing
	// beside it.
	half := &outFile{path: full}
	if _, err := half.Write([]byte("half an archive")); err != nil {
		t.Fatal(err)
	}
	if err := half.close(io.ErrShortWrite); err == nil {
		t.Error("the failure was lost")
	}
	if after, _ := os.ReadFile(full); !bytes.Equal(after, archive) {
		t.Error("a failure mid-write destroyed the earlier backup")
	}
	if parts, _ := filepath.Glob(filepath.Join(dir, ".quizzotic-*")); len(parts) != 0 {
		t.Errorf("left behind: %v", parts)
	}

	// A missing file: the archive is kept, the exit status says so.
	from.Remove(imgs[0].Key())
	partial := filepath.Join(dir, "partial.zip")
	if code, errs := export(partial); code != 1 || !strings.Contains(errs, "incomplete") || !strings.Contains(errs, imgs[0].ID.String()) {
		t.Errorf("incomplete export: %d %q", code, errs)
	}
	kept, err := os.ReadFile(partial)
	if err != nil {
		t.Fatalf("the incomplete archive is gone: %v", err)
	}
	if n := len(storetest.ArchiveEntries(t, kept)); n != 4 {
		t.Errorf("%d entries in the incomplete archive", n)
	}

	// Replacing an earlier backup with an incomplete one is said, by name.
	linked := filepath.Join(dir, "latest.zip")
	if err := os.WriteFile(filepath.Join(dir, "old.zip"), archive, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("old.zip", linked); err != nil {
		t.Fatal(err)
	}
	if code, errs := export(linked); code != 1 || !strings.Contains(errs, "replaced the file that was at "+linked) {
		t.Errorf("incomplete export over a backup: %d %q", code, errs)
	}
	if dest, err := os.Readlink(linked); err != nil || dest != "old.zip" {
		t.Errorf("the symlink was replaced: %q %v", dest, err)
	}
	if info, err := os.Stat(linked); err != nil || info.Mode().Perm() != 0o640 || info.Size() == int64(len(archive)) {
		t.Errorf("target: %v %v", info, err)
	}

	// Into another bucket, under its own prefix, from a file and from a pipe.
	for name, args := range map[string][]string{"file": {"--in", full}, "pipe": nil} {
		to := fakebucket.Start(t)
		bucketEnv(t, to, "new/")
		var stdin io.Reader = strings.NewReader("")
		if args == nil {
			stdin = bytes.NewReader(archive)
		}
		var out, errs bytes.Buffer
		args = append(args, "--storage-url", url(name+".db"))
		if code := importCmd(t.Context(), args, stdin, &out, &errs); code != 0 || !strings.Contains(out.String(), "3 image(s)") {
			t.Fatalf("%s: import: %d %s %s", name, code, out.String(), errs.String())
		}
		for _, img := range imgs {
			if got, ok := to.Object("new/" + img.Key()); !ok || !bytes.Equal(got, files.Objects[img.Key()]) {
				t.Errorf("%s: image %s not written under the prefix", name, img.ID)
			}
		}
	}

	// No bucket: refused before the database exists, unless files are left out.
	t.Setenv("QUIZZOTIC_IMAGES_BUCKET", "")
	if code, _, errs := run(t, "import", "--storage-url", url("none.db"), "--in", full); code != 1 || !strings.Contains(errs, "--without-images") {
		t.Errorf("import without a bucket: %d %q", code, errs)
	}
	if _, err := os.Stat(filepath.Join(dir, "none.db")); err == nil {
		t.Error("the refused import created the database")
	}
	code, out, errs := run(t, "import", "--storage-url", url("none.db"), "--in", full, "--without-images")
	if code != 0 || !strings.Contains(out, "3 image(s) restored without a file") {
		t.Errorf("--without-images: %d %q %q", code, out, errs)
	}

	// A version 1 document on a pipe imports as before.
	doc := storetest.ArchiveEntries(t, archive)["export.json"]
	doc = storetest.Version1(t, doc)
	var o, e bytes.Buffer
	if code := importCmd(t.Context(), []string{"--storage-url", url("v1.db")}, bytes.NewReader(doc), &o, &e); code != 0 {
		t.Errorf("version 1 from a pipe: %d %s", code, e.String())
	}
}
