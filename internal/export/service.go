// SPDX-License-Identifier: Apache-2.0

package export

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/domain"
)

const (
	// FormatName is the document's `format` member.
	FormatName = "quizzotic-export"
	// FormatVersion is the version this build writes: a ZIP archive whose
	// export.json is the document. Import also reads version 1, which is the
	// document alone, without images.
	FormatVersion = 2

	pageSize = 500
)

// Service exports and imports a user's data.
type Service struct {
	tx      Transactor
	bucket  bucket.Bucket
	rebuild Rebuilder
	logger  *slog.Logger
}

// Option configures a Service.
type Option func(*Service)

// WithBucket sets where image files are read from and written to. It must be a
// nil interface, not a typed nil, when no bucket is configured.
func WithBucket(b bucket.Bucket) Option { return func(s *Service) { s.bucket = b } }

// WithRebuilder sets the hook an import runs after it commits, to recompute
// the projections from the imported attempt log.
func WithRebuilder(r Rebuilder) Option { return func(s *Service) { s.rebuild = r } }

// WithLogger sets where progress is logged; the default is slog.Default().
func WithLogger(l *slog.Logger) Option { return func(s *Service) { s.logger = l } }

// NewService builds a Service over tx.
func NewService(tx Transactor, opts ...Option) *Service {
	s := &Service{tx: tx, logger: slog.Default()}
	for _, o := range opts {
		o(s)
	}
	return s
}

// writeDocument writes export.json from repo, which the caller has bound to a
// snapshot, and returns the images it lists. It reads each table a page at a
// time in key order, so memory does not grow with the size of the log.
func writeDocument(ctx context.Context, repo Repo, owner domain.ID, w io.Writer) ([]imageInfo, error) {
	first, err := repo.Read(ctx, owner, Tables[0], nil, 1)
	if err != nil {
		return nil, err
	}
	if len(first) == 0 {
		return nil, ErrNotFound
	}

	bw := bufio.NewWriterSize(w, 64<<10)
	head, _ := json.Marshal(struct {
		Format  string `json:"format"`
		Version int    `json:"version"`
		UserID  string `json:"user_id"`
	}{FormatName, FormatVersion, owner.String()})
	// head is {"format":..,"version":..,"user_id":..}; reopen it for "tables".
	bw.Write(head[:len(head)-1])
	bw.WriteString(`,"tables":{`)

	var images []imageInfo
	counts := map[string]int{}
	for i, t := range Tables {
		if i > 0 {
			bw.WriteByte(',')
		}
		name, _ := json.Marshal(t.Name)
		bw.Write(name)
		bw.WriteString(`:[`)
		var after Row
		for done := false; !done; {
			rows, err := repo.Read(ctx, owner, t, after, pageSize)
			if err != nil {
				return nil, fmt.Errorf("export: read %s: %w", t.Name, err)
			}
			for _, row := range rows {
				if counts[t.Name] > 0 {
					bw.WriteByte(',')
				}
				if err := writeRow(bw, t, row); err != nil {
					return nil, fmt.Errorf("export: write %s: %w", t.Name, err)
				}
				counts[t.Name]++
				if t.Name == imagesTable {
					img, err := imageOfRow(row)
					if err != nil {
						return nil, fmt.Errorf("export: %w", err)
					}
					images = append(images, img)
				}
			}
			if len(rows) < pageSize {
				done = true
			}
			if len(rows) > 0 {
				after = rows[len(rows)-1]
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		bw.WriteByte(']')
	}
	bw.WriteString(`},"counts":`)
	c, _ := json.Marshal(counts)
	bw.Write(c)
	bw.WriteString("}\n")
	return images, bw.Flush()
}

// writeRow writes one row as a JSON object with its keys sorted, so the same
// data always produces the same bytes.
func writeRow(w *bufio.Writer, t Table, row Row) error {
	for _, c := range t.Cols {
		if c.Kind != JSON || row[c.Name] == nil {
			continue
		}
		raw, ok := row[c.Name].(json.RawMessage)
		if !ok {
			return fmt.Errorf("column %s is not JSON", c.Name)
		}
		canon, err := canonicalJSON(raw)
		if err != nil {
			return fmt.Errorf("column %s: %w", c.Name, err)
		}
		row[c.Name] = canon
	}
	b, err := json.Marshal(map[string]any(row))
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// canonicalJSON re-encodes a JSON value with sorted object keys and compact
// whitespace. Postgres stores jsonb, which reorders keys and drops spacing, so
// without this the two backends would export the same value differently.
func canonicalJSON(raw []byte) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}
