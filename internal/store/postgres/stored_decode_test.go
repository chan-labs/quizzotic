// SPDX-License-Identifier: Apache-2.0

package postgres

import (
	"strings"
	"testing"
)

// Postgres twin of the sqlite test: a stored JSON column that does not decode
// must not put its bytes, values or type names in the error. No database
// needed: decodeResult is the shared tag operation result decode, and the
// other sites call platform.DecodeStored the same way.
func TestDecodeResultErrorOmitsStoredData(t *testing.T) {
	const sentinel = "col-sentinel-0e5d"
	for _, raw := range []string{`{"x":` + sentinel + `}`, `[]`} {
		_, err := decodeResult([]byte(raw))
		if err == nil {
			t.Fatalf("%s: want an error", raw)
		}
		for _, leak := range []string{sentinel, "character", "Go struct", "Go value", "tags."} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("error %q carries %q", err, leak)
			}
		}
	}
}
