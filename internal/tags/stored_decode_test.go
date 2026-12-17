// SPDX-License-Identifier: Apache-2.0

package tags

import (
	"strings"
	"testing"
)

// A stored split payload that does not decode must not put its bytes or type
// names in the error: it reaches trace spans.
func TestCreatedTagIDsErrorOmitsStoredData(t *testing.T) {
	const sentinel = "payload-sentinel-6a10"
	for _, payload := range []string{`{"created":` + sentinel + `}`, `{"created":"` + sentinel + `"}`} {
		_, err := createdTagIDs(Operation{Kind: OpSplit, Payload: []byte(payload)})
		if err == nil {
			t.Fatalf("payload %s: want an error", payload)
		}
		for _, leak := range []string{sentinel, "character", "Go struct", "Go value", "domain."} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("error %q carries %q", err, leak)
			}
		}
	}
}
