// SPDX-License-Identifier: Apache-2.0

package problems

import (
	"strings"
	"testing"
)

// A stored payload that does not decode must not put its bytes or type names
// in the error: it reaches trace spans.
func TestPromptPayloadErrorOmitsStoredData(t *testing.T) {
	const sentinel = "payload-sentinel-2f77"
	s := &Service{}
	for _, typ := range []string{TypeMCQ, TypeCloze} {
		for _, payload := range []string{`{"x":` + sentinel + `}`, `{"choices":"` + sentinel + `","blanks":"` + sentinel + `"}`} {
			_, err := s.promptPayload(Version{Type: typ, Payload: []byte(payload)})
			if err == nil {
				t.Fatalf("%s %s: want an error", typ, payload)
			}
			for _, leak := range []string{sentinel, "character", "Go struct", "Go value", "problems.", "[]"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("%s: error %q carries %q", typ, err, leak)
				}
			}
		}
	}
}

func TestPromptPayloadUnknownTypeOmitsStoredType(t *testing.T) {
	const sentinel = "type-sentinel-b3e8"
	_, err := (&Service{}).promptPayload(Version{Type: sentinel, Payload: []byte(`{}`)})
	if err == nil || strings.Contains(err.Error(), sentinel) {
		t.Errorf("err = %v, want an error without the stored type", err)
	}
}
