// SPDX-License-Identifier: Apache-2.0

package attempts

import (
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/problems"
)

// A stored payload that does not decode must not put its bytes or type names
// in the error: it reaches trace spans.
func TestGradeStoredPayloadErrorOmitsData(t *testing.T) {
	const sentinel = "payload-sentinel-91cc"
	grade := map[string]func(problems.AnswerSubject, []byte) error{
		"mcq":   func(s problems.AnswerSubject, r []byte) error { _, err := gradeMCQ(s, r); return err },
		"cloze": func(s problems.AnswerSubject, r []byte) error { _, err := gradeCloze(s, r); return err },
	}
	for name, g := range grade {
		for _, payload := range []string{`{"x":` + sentinel + `}`, `{"choices":"` + sentinel + `","blanks":"` + sentinel + `"}`} {
			err := g(problems.AnswerSubject{Payload: []byte(payload)}, []byte(`{}`))
			if err == nil {
				t.Fatalf("%s %s: want an error", name, payload)
			}
			for _, leak := range []string{sentinel, "character", "Go struct", "Go value", "problems.", "[]"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("%s: error %q carries %q", name, err, leak)
				}
			}
		}
	}
}
