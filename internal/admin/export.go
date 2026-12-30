// SPDX-License-Identifier: Apache-2.0

package admin

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/export"
	"github.com/chan-labs/quizzotic/internal/store"
	"github.com/chan-labs/quizzotic/internal/store/driver"
)

// settings is what export and import read from the config file, or, with
// --storage-url, from the environment.
type settings struct {
	url    string
	sched  config.Scheduling
	bucket bucket.Bucket // nil when none is configured
}

// setBucket sets s.bucket from the images block; it stays nil when no
// bucket is configured. The bucket is not contacted.
func (s *settings) setBucket(c config.Images) error {
	if c.Bucket == "" {
		return nil
	}
	b, err := bucket.New(bucket.Options{
		Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, Prefix: c.Prefix, PathStyle: c.PathStyle,
		AccessKeyID: string(c.AccessKeyID), SecretAccessKey: string(c.SecretAccessKey),
	})
	if err != nil {
		return fmt.Errorf("images: %w", err)
	}
	s.bucket = b
	return nil
}

// loadSettings reads them without opening anything.
func loadSettings(cfgPath, storageURL string) (settings, error) {
	s := settings{url: storageURL, sched: config.Default().Scheduling}
	var images config.Images
	if s.url == "" {
		cfg, err := config.Load(cfgPath, nil)
		if err != nil {
			return s, err
		}
		s.url, s.sched, images = cfg.Storage.URL, cfg.Scheduling, cfg.Images
	} else {
		var err error
		if images, err = config.ImagesFromEnv(os.Environ()); err != nil {
			return s, err
		}
	}
	return s, s.setBucket(images)
}

func (s settings) service(st store.Store, stderr io.Writer) *export.Service {
	return store.NewMastery(store.NewCards(s.sched), domain.SystemClock{}).
		ExportService(st, slog.New(slog.NewTextHandler(stderr, nil)), export.WithBucket(s.bucket))
}

// outFile writes --out. Nothing is touched before the first write. The data
// goes to a temporary file beside the target, which takes the target's name
// only once it is complete, so a failure leaves an earlier backup as it was. A
// device or pipe is written to directly.
type outFile struct {
	path string
	f    *os.File
	// temp is set while f is to be renamed to target.
	temp, target string
	replaced     bool // there was a file at path
}

func (o *outFile) Write(b []byte) (int, error) {
	if o.f == nil {
		if err := o.open(); err != nil {
			return 0, err
		}
	}
	return o.f.Write(b)
}

func (o *outFile) open() error {
	o.target = o.path
	mode := os.FileMode(0o600)
	info, err := os.Stat(o.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	case info.IsDir():
		return fmt.Errorf("%s is a directory", o.path)
	case !info.Mode().IsRegular():
		o.f, err = os.OpenFile(o.path, os.O_WRONLY, 0)
		return err
	default:
		// Write through a symlink instead of replacing it, and keep the
		// permissions of the file being replaced.
		if o.target, err = filepath.EvalSymlinks(o.path); err != nil {
			return err
		}
		mode, o.replaced = info.Mode().Perm(), true
	}
	f, err := os.CreateTemp(filepath.Dir(o.target), ".quizzotic-*.part")
	if err != nil {
		return err
	}
	o.f, o.temp = f, f.Name()
	return f.Chmod(mode)
}

// close finishes the file: after success it takes the target's name, after a
// failure it is removed.
func (o *outFile) close(failed error) error {
	if o.f == nil {
		return failed
	}
	err := failed
	if err == nil && o.temp != "" {
		err = o.f.Sync()
	}
	if cerr := o.f.Close(); err == nil {
		err = cerr
	}
	if o.temp == "" {
		return err
	}
	if err == nil {
		err = os.Rename(o.temp, o.target)
	}
	if err != nil {
		_ = os.Remove(o.temp)
	}
	return err
}

// maxListedMissing is how many missing files the warning names; missing.json
// in the archive names them all.
const maxListedMissing = 20

// exportCmd implements `quizzotic admin export [--user ID] [--out file]`: it
// writes all of one user's data as a ZIP archive. The instance is only read.
// An archive that lacks image files is kept, with a warning and exit status 1.
func exportCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("admin export", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default "+config.DefaultPath+")")
	storageURL := fs.String("storage-url", "", "storage URL; when set, the config file is not read (QUIZZOTIC_IMAGES_* name the bucket)")
	user := fs.String("user", "", "user ID to export (default: the only user)")
	out := fs.String("out", "", "write the ZIP archive to this file instead of standard output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: quizzotic admin export [--user <user id>] [--out file.zip] [--config file | --storage-url url]")
		return 2
	}
	var id domain.ID
	if *user != "" {
		var err error
		if id, err = domain.ParseID(*user); err != nil {
			fmt.Fprintf(stderr, "quizzotic: --user: %v\n", err)
			return 2
		}
	}

	conf, err := loadSettings(*cfgPath, *storageURL)
	if err != nil {
		fmt.Fprintf(stderr, "quizzotic: %v\n", err)
		return 1
	}
	st, err := driver.Open(ctx, conf.url)
	if err != nil {
		fmt.Fprintf(stderr, "quizzotic: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()
	if id.IsNil() {
		u, err := st.Users().Sole(ctx)
		switch {
		case errors.Is(err, auth.ErrAmbiguous):
			fmt.Fprintln(stderr, "quizzotic: the instance has several users; choose one with --user")
			return 1
		case errors.Is(err, auth.ErrNotFound):
			fmt.Fprintln(stderr, "quizzotic: the instance has no users to export")
			return 1
		case err != nil:
			fmt.Fprintf(stderr, "quizzotic: %v\n", err)
			return 1
		}
		id = u.ID
	}

	var rep export.Report
	w, file := stdout, (*outFile)(nil)
	if *out != "" {
		file = &outFile{path: *out}
		w = file
	}
	rep, err = conf.service(st, stderr).Export(ctx, id, w)
	if file != nil {
		err = file.close(err)
	}
	switch {
	case errors.Is(err, export.ErrNotFound):
		fmt.Fprintf(stderr, "quizzotic: no such user %s\n", id)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "quizzotic: export: %v\n", err)
		return 1
	}
	if len(rep.Missing) > 0 {
		fmt.Fprintf(stderr, "quizzotic: warning: the export is incomplete: %d of %d image file(s) are not in it (listed in missing.json)\n",
			len(rep.Missing), rep.Images)
		if file != nil && file.replaced {
			fmt.Fprintf(stderr, "quizzotic: warning: this incomplete archive replaced the file that was at %s\n", *out)
		} else if file != nil {
			fmt.Fprintf(stderr, "quizzotic: warning: the incomplete archive is at %s\n", *out)
		}
		for _, m := range rep.Missing[:min(len(rep.Missing), maxListedMissing)] {
			fmt.Fprintf(stderr, "  %s %s\n", m.ImageID, m.Reason)
		}
		return 1
	}
	return 0
}

// zipMagic starts every ZIP archive, and no JSON document.
var zipMagic = []byte("PK\x03\x04")

// openImport tells a version 2 archive from a version 1 document by its
// content. An archive needs random access, so one that arrives on a pipe is
// copied to a temporary file first. It returns either the archive or the
// document; the caller calls done.
func openImport(f *os.File, r io.Reader) (arch *export.ZipArchive, doc io.Reader, done func(), err error) {
	done = func() {}
	br := bufio.NewReader(r)
	magic, err := br.Peek(len(zipMagic))
	if !bytes.Equal(magic, zipMagic) {
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, nil, done, err
		}
		return nil, br, done, nil
	}
	var size int64
	info, statErr := os.FileInfo(nil), errors.New("not a file")
	if f != nil {
		info, statErr = f.Stat()
	}
	if statErr == nil && info.Mode().IsRegular() {
		size = info.Size()
	} else {
		tmp, err := os.CreateTemp("", "quizzotic-import-*.zip")
		if err != nil {
			return nil, nil, done, fmt.Errorf("temporary file: %w", err)
		}
		done = func() {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
		if size, err = io.Copy(tmp, br); err != nil {
			return nil, nil, done, fmt.Errorf("copying the archive to a temporary file: %w", err)
		}
		f = tmp
	}
	arch, err = export.OpenArchive(f, size)
	return arch, nil, done, err
}

// importCmd implements `quizzotic admin import [--in file]`: it restores an
// export into an empty instance (migrating the schema first) and rebuilds
// cards and mastery. A non-empty instance is refused and left untouched.
func importCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("admin import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfgPath := fs.String("config", "", "config file (default "+config.DefaultPath+")")
	storageURL := fs.String("storage-url", "", "storage URL; when set, the config file is not read (built-in scheduling defaults apply; QUIZZOTIC_IMAGES_* name the bucket)")
	in := fs.String("in", "", "read this file instead of standard input")
	without := fs.Bool("without-images", false, "restore image rows without their files")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: quizzotic admin import [--in file] [--without-images] [--config file | --storage-url url]")
		return 2
	}
	r := stdin
	file, _ := stdin.(*os.File)
	if *in != "" {
		f, err := os.Open(*in)
		if err != nil {
			fmt.Fprintf(stderr, "quizzotic: %v\n", err)
			return 1
		}
		defer func() { _ = f.Close() }()
		r, file = f, f
	}

	conf, err := loadSettings(*cfgPath, *storageURL)
	if err != nil {
		fmt.Fprintf(stderr, "quizzotic: %v\n", err)
		return 1
	}
	arch, doc, done, err := openImport(file, r)
	defer done()
	if err != nil {
		fmt.Fprintf(stderr, "quizzotic: import: %v\n", err)
		return 1
	}
	// Before anything is written, the database included.
	if arch != nil && arch.HasImageFiles() && conf.bucket == nil && !*without {
		fmt.Fprintln(stderr, "quizzotic: import: the archive holds image files and no bucket is configured; set images.bucket (or QUIZZOTIC_IMAGES_* with --storage-url), or pass --without-images")
		return 1
	}

	st, err := driver.Open(ctx, conf.url)
	if err != nil {
		fmt.Fprintf(stderr, "quizzotic: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()
	if _, err := st.Migrate(ctx); err != nil {
		fmt.Fprintf(stderr, "quizzotic: migrate: %v\n", err)
		return 1
	}
	svc := conf.service(st, stderr)
	var sum export.Summary
	if arch != nil {
		sum, err = svc.ImportArchive(ctx, arch, export.ImportOptions{WithoutImages: *without})
	} else {
		sum, err = svc.Import(ctx, doc)
	}
	switch {
	case errors.Is(err, export.ErrNotEmpty):
		fmt.Fprintln(stderr, "quizzotic: import refused: the instance already has users; import into an empty database")
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "quizzotic: import: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "imported user %s: %d problem(s), %d tag(s), %d quiz(zes), %d attempt(s), %d image(s)\n",
		sum.UserID, sum.Rows["problems"], sum.Rows["tags"], sum.Rows["quizzes"], sum.Rows["attempts"], sum.Rows["images"])
	if sum.WithoutFile > 0 {
		fmt.Fprintf(stdout, "%d image(s) restored without a file: each shows its alt text until the same file is uploaded again\n", sum.WithoutFile)
	}
	return 0
}
