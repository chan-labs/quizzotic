// SPDX-License-Identifier: Apache-2.0

package export

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/imagefile"
	"github.com/chan-labs/quizzotic/internal/platform"
)

const (
	importBatch      = 500
	importBatchBytes = 8 << 20
	// maxValueBytes bounds what the decoder holds for one row or other value.
	maxValueBytes = 128 << 20
	// An archive may expand to inflateRatio times its size, and at least to
	// minInflated, in its document and again in its image files.
	inflateRatio = 200
	minInflated  = 1 << 30
	// maxDirectoryBytes bounds the ZIP directory, which is read into memory.
	maxDirectoryBytes = 128 << 20
	maxMissingBytes   = 64 << 20
	// maxImageBytes is the largest file any upload can have stored. An import
	// does not apply the configured limit, which may have been lowered since.
	maxImageBytes = config.MaxImageBytes
)

// Summary says what an import wrote.
type Summary struct {
	UserID domain.ID
	// Rows is the number of rows written per table.
	Rows map[string]int
	// Files is the number of image files written to the bucket, and
	// WithoutFile the number of images restored without theirs.
	Files, WithoutFile int
}

// Import restores a version 1 document into an empty instance, in one
// transaction (a failure leaves the instance empty), preserving every ID. It
// then rebuilds the projections. It returns ErrNotEmpty when any user exists
// and an error wrapping ErrInvalid for a document it cannot accept.
func (s *Service) Import(ctx context.Context, r io.Reader) (_ Summary, err error) {
	ctx, end := platform.TraceMethod(ctx, "export.Import")
	defer end(&err)
	sum, err := s.insert(ctx, r, 1, math.MaxInt64)
	if err != nil {
		return Summary{}, err
	}
	return sum, s.finish(ctx, sum)
}

// insert writes the document's rows in one transaction.
func (s *Service) insert(ctx context.Context, r io.Reader, version int, limit int64) (Summary, error) {
	var sum Summary
	err := s.tx.InTx(ctx, func(repo Repo) error {
		has, err := repo.HasUsers(ctx)
		if err != nil {
			return err
		}
		if has {
			return ErrNotEmpty
		}
		sum, err = readDocument(ctx, newDocumentReader(r, limit), repo, version)
		return err
	})
	return sum, err
}

func (s *Service) finish(ctx context.Context, sum Summary) error {
	s.logger.Info("import committed", slog.String("user", sum.UserID.String()), slog.Int("attempts", sum.Rows[attemptsTable]))
	if s.rebuild != nil {
		if err := s.rebuild.Rebuild(ctx, sum.UserID); err != nil {
			return fmt.Errorf("export: imported, but rebuilding cards and mastery failed (run `quizzotic admin rebuild`): %w", err)
		}
	}
	return nil
}

// ZipArchive is a version 2 export whose directory has been checked.
type ZipArchive struct {
	size      int64
	doc, miss *zip.File
	files     map[domain.ID]*zip.File
}

// HasImageFiles reports whether the archive holds any.
func (z *ZipArchive) HasImageFiles() bool { return len(z.files) > 0 }

// budgetReaderAt limits how much the ZIP reader may read while it loads the
// directory into memory.
type budgetReaderAt struct {
	r    io.ReaderAt
	left int64
	off  bool
}

func (b *budgetReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if !b.off {
		if b.left -= int64(len(p)); b.left < 0 {
			return 0, errors.New("the directory of the archive is too large")
		}
	}
	return b.r.ReadAt(p, off)
}

// OpenArchive reads the directory of an archive and refuses any entry that an
// export does not write: the only names are export.json, missing.json and
// images/<image id>, each at most once. Nothing is ever written under a name
// from the archive.
func OpenArchive(r io.ReaderAt, size int64) (*ZipArchive, error) {
	br := &budgetReaderAt{r: r, left: maxDirectoryBytes}
	zr, err := zip.NewReader(br, size)
	if err != nil {
		return nil, invalid("not a readable ZIP archive: %v", err)
	}
	br.off = true
	z := &ZipArchive{size: size, files: map[domain.ID]*zip.File{}}
	for _, f := range zr.File {
		if f.Method != zip.Store && f.Method != zip.Deflate || f.Flags&1 != 0 {
			return nil, invalid("entry %.80q is encrypted or uses an unsupported compression", f.Name)
		}
		var dup bool
		switch id, isImage := strings.CutPrefix(f.Name, imagePrefix); {
		case f.Name == documentEntry:
			dup, z.doc = z.doc != nil, f
		case f.Name == missingEntry:
			dup, z.miss = z.miss != nil, f
		case isImage:
			parsed, ok := canonicalID(id)
			if !ok {
				return nil, invalid("unexpected entry %.80q", f.Name)
			}
			_, dup = z.files[parsed]
			z.files[parsed] = f
		default:
			return nil, invalid("unexpected entry %.80q", f.Name)
		}
		if dup {
			return nil, invalid("entry %q appears twice", f.Name)
		}
	}
	if z.doc == nil || z.miss == nil {
		return nil, invalid("the archive lacks %s or %s", documentEntry, missingEntry)
	}
	return z, nil
}

func canonicalID(s string) (domain.ID, bool) {
	id, err := domain.ParseID(s)
	return id, err == nil && id.String() == s
}

func (z *ZipArchive) limit() int64 {
	if z.size > math.MaxInt64/inflateRatio {
		return math.MaxInt64
	}
	return max(minInflated, z.size*inflateRatio)
}

// ImportOptions tunes ImportArchive.
type ImportOptions struct {
	// WithoutImages restores the image rows and leaves their files out.
	WithoutImages bool
}

// ImportArchive restores a version 2 archive into an empty instance. The whole
// archive is checked before anything is written; then the image files go to
// the bucket, and then the rows are committed in one transaction. A failure
// can leave files in the bucket, which a rerun overwrites.
func (s *Service) ImportArchive(ctx context.Context, z *ZipArchive, o ImportOptions) (_ Summary, err error) {
	ctx, end := platform.TraceMethod(ctx, "export.ImportArchive")
	defer end(&err)
	upload := !o.WithoutImages && z.HasImageFiles()
	if upload && s.bucket == nil {
		return Summary{}, ErrNoBucket
	}
	// Refuse a used instance before touching its bucket.
	if err := s.tx.InTx(ctx, func(repo Repo) error {
		has, err := repo.HasUsers(ctx)
		if err == nil && has {
			return ErrNotEmpty
		}
		return err
	}); err != nil {
		return Summary{}, err
	}

	check := &checker{images: map[domain.ID]imageInfo{}, hashes: map[string]bool{}}
	var owner domain.ID
	err = z.read(z.doc, z.limit(), func(r io.Reader) error {
		sum, err := readDocument(ctx, newDocumentReader(r, z.limit()), check, FormatVersion)
		owner = sum.UserID
		return err
	})
	if err != nil {
		return Summary{}, err
	}
	if err := z.match(check.images); err != nil {
		return Summary{}, err
	}

	uploaded := 0
	if upload {
		var total int64
		for id := range z.files {
			total += check.images[id].bytes
		}
		if total > z.limit() {
			return Summary{}, invalid("the image files expand to far more than the archive holds")
		}
		// Every file first, so that a bad one leaves the bucket untouched.
		for id, f := range z.files {
			if _, err := z.readImage(f, check.images[id]); err != nil {
				return Summary{}, err
			}
			if err := ctx.Err(); err != nil {
				return Summary{}, err
			}
		}
		for id, f := range z.files {
			img := check.images[id]
			data, err := z.readImage(f, img)
			if err != nil {
				return Summary{}, err
			}
			if err := s.bucket.Put(ctx, objectKey(owner, id), data, img.mediaType); err != nil {
				return Summary{}, fmt.Errorf("export: writing image %s to the bucket: %w", id, err)
			}
			uploaded++
		}
	}

	var sum Summary
	err = z.read(z.doc, z.limit(), func(r io.Reader) error {
		sum, err = s.insert(ctx, r, FormatVersion, z.limit())
		return err
	})
	if err != nil {
		return Summary{}, err
	}
	sum.Files, sum.WithoutFile = uploaded, len(check.images)-uploaded
	return sum, s.finish(ctx, sum)
}

// read passes an entry's content, limited to max bytes, to fn.
func (z *ZipArchive) read(f *zip.File, limit int64, fn func(io.Reader) error) error {
	if f.UncompressedSize64 > uint64(limit) { //nolint:gosec // G115: limit is positive
		return invalid("entry %q is too large", f.Name)
	}
	rc, err := f.Open()
	if err != nil {
		return invalid("entry %q: %v", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	return fn(rc)
}

// readImage returns the file of an image after checking that it is the one the
// row describes and that an upload would accept it.
func (z *ZipArchive) readImage(f *zip.File, img imageInfo) ([]byte, error) {
	var data []byte
	err := z.read(f, img.bytes, func(r io.Reader) error {
		// A directory entry can state any size, so the read is bounded too.
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(io.LimitReader(r, img.bytes+1)); err != nil {
			return invalid("entry %q: %v", f.Name, err)
		}
		data = buf.Bytes()
		return nil
	})
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != img.bytes || hex.EncodeToString(sum[:]) != img.sha256 {
		return nil, invalid("the file of image %s does not have the recorded size and hash", img.id)
	}
	file, err := imagefile.Clean(data, maxImageBytes)
	if err != nil {
		return nil, invalid("the file of image %s: %v", img.id, err)
	}
	if string(file.Type) != img.mediaType || int64(file.Width) != img.width ||
		int64(file.Height) != img.height || int64(file.Frames) != img.frames {
		return nil, invalid("the file of image %s does not match its row", img.id)
	}
	return data, nil
}

// match checks that each image row has a file or is listed as missing, not
// both, and that nothing else is in either place.
func (z *ZipArchive) match(rows map[domain.ID]imageInfo) error {
	var doc missingDocument
	err := z.read(z.miss, maxMissingBytes, func(r io.Reader) error {
		dec := json.NewDecoder(io.LimitReader(r, maxMissingBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&doc); err != nil {
			return invalid("%s: %v", missingEntry, err)
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return invalid("%s: unexpected data after the document", missingEntry)
		}
		return nil
	})
	if err != nil {
		return err
	}
	missing := map[domain.ID]bool{}
	for _, m := range doc.Missing {
		id, ok := canonicalID(m.ImageID)
		if _, known := rows[id]; !ok || !known || missing[id] || z.files[id] != nil {
			return invalid("%s does not match the images of the archive", missingEntry)
		}
		missing[id] = true
	}
	for id := range z.files {
		if _, ok := rows[id]; !ok {
			return invalid("the archive holds a file for image %s, which %s does not list", id, documentEntry)
		}
	}
	for id := range rows {
		if z.files[id] == nil && !missing[id] {
			return invalid("image %s has no file and is not listed in %s", id, missingEntry)
		}
	}
	return nil
}

// checker is a Repo that writes nothing: the first pass over an archive's
// document collects its images and checks what refers to them.
type checker struct {
	images map[domain.ID]imageInfo
	hashes map[string]bool
}

func (c *checker) Read(context.Context, domain.ID, Table, Row, int) ([]Row, error) { return nil, nil }
func (c *checker) SetColumn(context.Context, Table, Row, string, any) error        { return nil }
func (c *checker) HasUsers(context.Context) (bool, error)                          { return false, nil }

func (c *checker) Insert(_ context.Context, t Table, rows []Row) error {
	for _, row := range rows {
		switch t.Name {
		case imagesTable:
			img, err := imageOfRow(row)
			if err != nil {
				return invalid("%v", err)
			}
			if _, ok := c.images[img.id]; ok || c.hashes[img.sha256] {
				return invalid("two images have the same ID or hash")
			}
			c.images[img.id], c.hashes[img.sha256] = img, true
		case imageRefsTable:
			s, _ := row["image_id"].(string)
			id, ok := canonicalID(s)
			if _, known := c.images[id]; !ok || !known {
				return invalid("a reference names an image the document does not hold")
			}
		}
	}
	return nil
}

// checkImageRow holds the values of an image row to what an upload can make.
func checkImageRow(row Row) error {
	num := func(name string, hi int64) bool {
		v, _ := row[name].(int64)
		return v >= 1 && v <= hi
	}
	id, _ := row["id"].(string)
	if _, ok := canonicalID(id); !ok {
		return errors.New("id is not an ID")
	}
	hash, _ := row["sha256"].(string)
	if b, err := hex.DecodeString(hash); err != nil || len(b) != sha256.Size || strings.ToLower(hash) != hash {
		return errors.New("sha256 is not a lower-case SHA-256")
	}
	switch mt, _ := row["media_type"].(string); imagefile.MediaType(mt) {
	case imagefile.PNG, imagefile.JPEG, imagefile.WebP, imagefile.GIF:
	default:
		return errors.New("unsupported media_type")
	}
	if !num("bytes", maxImageBytes) || !num("width", imagefile.MaxSide) || !num("height", imagefile.MaxSide) ||
		!num("frames", imagefile.MaxFrames) {
		return errors.New("size, dimensions or frames are out of range")
	}
	if row["state"] != "ready" {
		return errors.New("state is not ready")
	}
	return nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// documentReader decodes a document while bounding what it may hold.
type documentReader struct {
	dec *json.Decoder
	in  *budget
}

// budget fails a read once the whole document, or the value being decoded,
// passes its limit.
type budget struct {
	r            io.Reader
	total, value int64
}

func (b *budget) Read(p []byte) (int, error) {
	if b.total <= 0 || b.value <= 0 {
		return 0, errors.New("the document, or one value in it, is too large")
	}
	n, err := b.r.Read(p)
	b.total -= int64(n)
	b.value -= int64(n)
	return n, err
}

func newDocumentReader(r io.Reader, limit int64) *documentReader {
	b := &budget{r: r, total: limit, value: maxValueBytes}
	return &documentReader{dec: json.NewDecoder(b), in: b}
}

// next returns the decoder with a fresh allowance for one value.
func (d *documentReader) next() *json.Decoder {
	d.in.value = maxValueBytes
	return d.dec
}

func readDocument(ctx context.Context, d *documentReader, repo Repo, version int) (Summary, error) {
	sum := Summary{Rows: map[string]int{}}
	if err := expectDelim(d, '{'); err != nil {
		return sum, err
	}
	var haveFormat, haveVersion, haveTables, haveCounts bool
	// A repeated member would replace a value that was already checked against.
	seen := map[string]bool{}
	for d.next().More() {
		key, err := readKey(d)
		if err != nil {
			return sum, err
		}
		if seen[key] {
			return sum, invalid("member %.80q appears twice", key)
		}
		seen[key] = true
		switch key {
		case "format":
			var f string
			if err := d.next().Decode(&f); err != nil || f != FormatName {
				return sum, invalid("format is not %q", FormatName)
			}
			haveFormat = true
		case "version":
			var v json.Number
			if err := d.next().Decode(&v); err != nil {
				return sum, invalid("version: %v", err)
			}
			switch {
			case v.String() == strconv.Itoa(version):
			case version == 1 && v.String() == strconv.Itoa(FormatVersion):
				return sum, invalid("this is the export.json of a version %d archive; import the .zip file itself", FormatVersion)
			default:
				return sum, invalid("unsupported export version %.20s (this build reads version 1 as a JSON file and version %d as a ZIP archive)", v, FormatVersion)
			}
			haveVersion = true
		case "user_id":
			var s string
			if err := d.next().Decode(&s); err != nil {
				return sum, invalid("user_id: %v", err)
			}
			if sum.UserID, err = domain.ParseID(s); err != nil {
				return sum, invalid("user_id: %v", err)
			}
		case "tables":
			if !haveFormat || !haveVersion || sum.UserID.IsNil() {
				return sum, invalid("format, version and user_id must come before tables")
			}
			if err := readTables(ctx, d, repo, version, &sum); err != nil {
				return sum, err
			}
			haveTables = true
		case "counts":
			counts := map[string]int{}
			err := readObject(d, tableNamed, func(table string, dec *json.Decoder) error {
				var n int
				err := dec.Decode(&n)
				counts[table] = n
				return err
			})
			if err != nil {
				return sum, invalid("counts: %v", err)
			}
			if !haveTables {
				return sum, invalid("counts must come after tables")
			}
			for _, t := range Tables {
				if counts[t.Name] != sum.Rows[t.Name] {
					return sum, invalid("%s has %d rows but counts says %d (truncated or edited file)",
						t.Name, sum.Rows[t.Name], counts[t.Name])
				}
			}
			haveCounts = true
		default:
			return sum, invalid("unknown member %.80q", key)
		}
	}
	if err := expectDelim(d, '}'); err != nil {
		return sum, err
	}
	if _, err := d.next().Token(); !errors.Is(err, io.EOF) {
		return sum, invalid("unexpected data after the document")
	}
	if !haveTables || !haveCounts {
		return sum, invalid("missing tables or counts")
	}
	return sum, nil
}

func expectDelim(d *documentReader, want json.Delim) error {
	tok, err := d.next().Token()
	if err != nil {
		return invalid("%v", err)
	}
	if got, ok := tok.(json.Delim); !ok || got != want {
		return invalid("expected %q", rune(want))
	}
	return nil
}

func readKey(d *documentReader) (string, error) {
	tok, err := d.next().Token()
	if err != nil {
		return "", invalid("%v", err)
	}
	k, ok := tok.(string)
	if !ok {
		return "", invalid("expected a member name")
	}
	return k, nil
}

func readTables(ctx context.Context, d *documentReader, repo Repo, version int, sum *Summary) error {
	if err := expectDelim(d, '{'); err != nil {
		return err
	}
	for _, t := range Tables {
		if !t.inVersion(version) {
			continue
		}
		name, err := readKey(d)
		if err != nil {
			return err
		}
		if name != t.Name {
			return invalid("expected table %q next, found %.80q (tables must be complete and in order)", t.Name, name)
		}
		if err := readTable(ctx, d, repo, t, sum); err != nil {
			return err
		}
	}
	return expectDelim(d, '}')
}

type deferredSet struct {
	key   Row
	value any
}

func readTable(ctx context.Context, d *documentReader, repo Repo, t Table, sum *Summary) error {
	if err := expectDelim(d, '['); err != nil {
		return err
	}
	var batch []Row
	var batchBytes int
	var deferred []deferredSet
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := repo.Insert(ctx, t, batch); err != nil {
			return fmt.Errorf("export: insert into %s: %w", t.Name, err)
		}
		batch, batchBytes = batch[:0], 0
		return ctx.Err()
	}
	for d.next().More() {
		raw, err := readRow(d, t)
		if err != nil {
			return invalid("%s row %d: %v", t.Name, sum.Rows[t.Name]+1, err)
		}
		row, err := decodeRow(t, raw)
		if err == nil && t.Name == imagesTable {
			err = checkImageRow(row)
		}
		if err != nil {
			return invalid("%s row %d: %v", t.Name, sum.Rows[t.Name]+1, err)
		}
		if t.OwnerCol != "" && row[t.OwnerCol] != sum.UserID.String() {
			return invalid("%s row %d belongs to another user", t.Name, sum.Rows[t.Name]+1)
		}
		if t.Deferred != "" && row[t.Deferred] != nil {
			key := Row{}
			for _, k := range t.Key {
				key[k] = row[k]
			}
			deferred = append(deferred, deferredSet{key, row[t.Deferred]})
			row[t.Deferred] = nil
		}
		batch = append(batch, row)
		for _, v := range raw {
			batchBytes += len(v)
		}
		sum.Rows[t.Name]++
		if len(batch) >= importBatch || batchBytes >= importBatchBytes {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	if err := expectDelim(d, ']'); err != nil {
		return err
	}
	if t.Name == usersTable && sum.Rows[t.Name] != 1 {
		return invalid("users must hold exactly the exported user, found %d rows", sum.Rows[t.Name])
	}
	for _, set := range deferred {
		if err := repo.SetColumn(ctx, t, set.key, t.Deferred, set.value); err != nil {
			return fmt.Errorf("export: set %s.%s: %w", t.Name, t.Deferred, err)
		}
	}
	return nil
}

// readObject reads an object member by member, refusing a name that known
// does not accept or that was already read, so that no more is held than the
// expected members. The whole object is one value for the reader's limit.
func readObject(d *documentReader, known func(string) bool, value func(string, *json.Decoder) error) error {
	dec := d.next()
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return errors.New("expected an object")
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		name, _ := tok.(string)
		switch {
		case !known(name):
			return fmt.Errorf("unknown member %.80q", name)
		case seen[name]:
			return fmt.Errorf("member %q appears twice", name)
		}
		seen[name] = true
		if err := value(name, dec); err != nil {
			return err
		}
	}
	_, err = dec.Token() // the closing brace
	return err
}

func readRow(d *documentReader, t Table) (map[string]json.RawMessage, error) {
	raw := make(map[string]json.RawMessage, len(t.Cols))
	err := readObject(d, func(name string) bool {
		_, ok := t.Col(name)
		return ok
	}, func(name string, dec *json.Decoder) error {
		var v json.RawMessage
		err := dec.Decode(&v)
		raw[name] = v
		return err
	})
	return raw, err
}

func tableNamed(name string) bool {
	return slices.ContainsFunc(Tables, func(t Table) bool { return t.Name == name })
}

// decodeRow converts a JSON object into a Row of typed values, refusing
// unknown or missing columns and NULLs where the column is NOT NULL.
func decodeRow(t Table, raw map[string]json.RawMessage) (Row, error) {
	for name := range raw {
		if _, ok := t.Col(name); !ok {
			return nil, fmt.Errorf("unknown column %.80q", name)
		}
	}
	row := make(Row, len(t.Cols))
	for _, c := range t.Cols {
		b, ok := raw[c.Name]
		if !ok {
			return nil, fmt.Errorf("missing column %q", c.Name)
		}
		if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
			if !c.Null {
				return nil, fmt.Errorf("column %q is null", c.Name)
			}
			row[c.Name] = nil
			continue
		}
		v, err := decodeValue(c.Kind, b)
		if err != nil {
			return nil, fmt.Errorf("column %q: %w", c.Name, err)
		}
		row[c.Name] = v
	}
	return row, nil
}

func decodeValue(k Kind, b []byte) (any, error) {
	switch k {
	case Text:
		var v string
		err := json.Unmarshal(b, &v)
		return v, err
	case Int:
		var v int64
		err := json.Unmarshal(b, &v)
		return v, err
	case Real:
		var v float64
		err := json.Unmarshal(b, &v)
		return v, err
	case Bool:
		var v bool
		err := json.Unmarshal(b, &v)
		return v, err
	case Time:
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return nil, err
		}
		t, err := time.Parse(time.RFC3339Nano, s)
		return t.UTC(), err
	case JSON:
		if !json.Valid(b) {
			return nil, errors.New("not valid JSON")
		}
		var out bytes.Buffer
		if err := json.Compact(&out, b); err != nil {
			return nil, err
		}
		return json.RawMessage(out.Bytes()), nil
	}
	return nil, fmt.Errorf("unknown kind %d", k)
}
