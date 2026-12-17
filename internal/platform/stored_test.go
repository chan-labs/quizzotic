// SPDX-License-Identifier: Apache-2.0

package platform

import (
	"strings"
	"testing"
)

// A stored column that does not decode must not put its bytes, a value or a
// Go type name in the error: it reaches trace spans.
func TestDecodeStoredOmitsStoredData(t *testing.T) {
	const sentinel = "col-sentinel-3d9f"
	cases := map[string]struct {
		raw string
		dst any
	}{
		"syntax error":        {`{"a":` + sentinel + `}`, &map[string]int{}},
		"type mismatch":       {`{"a":"` + sentinel + `"}`, &map[string]int{}},
		"overflow with value": {`{"a":99999999999}`, &struct{ A int8 }{}},
	}
	for name, c := range cases {
		err := DecodeStored([]byte(c.raw), "test: column", c.dst)
		if err == nil {
			t.Fatalf("%s: want an error", name)
		}
		for _, leak := range []string{sentinel, "99999999999", "character", "Go value", "int8", "map["} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: error %q carries %q", name, err, leak)
			}
		}
		if !strings.Contains(err.Error(), "test: column") {
			t.Errorf("%s: error %q does not name the column", name, err)
		}
	}
	if err := DecodeStored([]byte(`{"a":1}`), "test: column", &map[string]int{}); err != nil {
		t.Errorf("valid JSON: %v", err)
	}
}
