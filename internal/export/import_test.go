// SPDX-License-Identifier: Apache-2.0

package export

import (
	"archive/zip"
	"bytes"
	"errors"
	"hash/crc32"
	"io"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/domain"
)

func archiveOf(t *testing.T, write func(*zip.Writer)) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	write(zw)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func open(data []byte) (*ZipArchive, error) {
	return OpenArchive(bytes.NewReader(data), int64(len(data)))
}

func TestOpenArchiveRefusesUnexpectedEntries(t *testing.T) {
	id := domain.NewIDGenerator(domain.SystemClock{}).New().String()
	base := []string{documentEntry, missingEntry}
	for name, entries := range map[string][]string{
		"duplicate document": append([]string{documentEntry}, base...),
		"duplicate image":    append([]string{imagePrefix + id, imagePrefix + id}, base...),
		"directory":          append([]string{imagePrefix}, base...),
		"nested":             append([]string{imagePrefix + "a/" + id}, base...),
		"traversal":          append([]string{imagePrefix + ".."}, base...),
		"backslash":          append([]string{`images\` + id}, base...),
		"no document":        {missingEntry},
		"empty":              {},
	} {
		data := archiveOf(t, func(zw *zip.Writer) {
			for _, e := range entries {
				if _, err := zw.Create(e); err != nil {
					t.Fatal(err)
				}
			}
		})
		if _, err := open(data); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	data := archiveOf(t, func(zw *zip.Writer) {
		for _, e := range base {
			if _, err := zw.CreateRaw(&zip.FileHeader{Name: e, Method: 99}); err != nil {
				t.Fatal(err)
			}
		}
	})
	if _, err := open(data); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown compression: %v", err)
	}
}

// A directory entry may state any size: reading stays bounded by what the row
// says, and a wrong size is refused.
func TestReadImageWithAFalseSize(t *testing.T) {
	content := bytes.Repeat([]byte{'x'}, 1000)
	for name, stated := range map[string]uint64{"smaller": 10, "larger": 1 << 40} {
		data := archiveOf(t, func(zw *zip.Writer) {
			w, err := zw.CreateRaw(&zip.FileHeader{Name: "x", Method: zip.Store, CRC32: crc32.ChecksumIEEE(content),
				CompressedSize64: uint64(len(content)), UncompressedSize64: stated})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = w.Write(content)
		})
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		z := &ZipArchive{size: int64(len(data))}
		if _, err := z.readImage(zr.File[0], imageInfo{bytes: 10, sha256: strings.Repeat("0", 64)}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

type endless struct{ b byte }

func (e endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = e.b
	}
	return len(p), nil
}

// A document cannot make the decoder hold, or read, without limit.
func TestDocumentIsBounded(t *testing.T) {
	head := `{"format":"quizzotic-export","version":1,"user_id":"`
	_, err := readDocument(t.Context(), newDocumentReader(io.MultiReader(strings.NewReader(head), endless{'a'}), 1<<40), &checker{}, 1)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "too large") {
		t.Errorf("one endless value: %v", err)
	}
	_, err = readDocument(t.Context(), newDocumentReader(io.MultiReader(strings.NewReader("{"), endless{' '}), 1<<20), &checker{}, 1)
	if !errors.Is(err, ErrInvalid) {
		t.Errorf("endless document: %v", err)
	}
}
