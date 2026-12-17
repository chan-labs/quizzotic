// SPDX-License-Identifier: Apache-2.0

package sqlite

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/chan-labs/quizzotic/internal/domain"
)

// A stored JSON column that does not decode must not put its bytes, values or
// type names in the error read back from the repo: it reaches trace spans.
func TestStoredJSONDecodeErrorsOmitData(t *testing.T) {
	const sentinel = "col-sentinel-8b41"
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	const uid, opID = "018f0000-0000-7000-8000-000000000001", "018f0000-0000-7000-8000-000000000002"
	user, perr := domain.ParseID(uid)
	if perr != nil {
		t.Fatal(perr)
	}
	op, perr := domain.ParseID(opID)
	if perr != nil {
		t.Fatal(perr)
	}
	bad := `{"x":` + sentinel + `}`
	for _, q := range []string{
		`INSERT INTO users (id, created_at, learning_steps) VALUES ('` + uid + `', 0, '` + bad + `')`,
		`INSERT INTO idempotency_keys (user_id, key, request_hash, status, headers, body, created_at, expires_at)
			VALUES ('` + uid + `', 'k', 'h', 200, '` + bad + `', x'', 0, 9999999999999)`,
		`INSERT INTO tag_operations (id, owner_id, kind, payload, status, proposed_by_kind, decided_by_kind,
			before_snapshot, created_at, decided_at, applied_at, result)
			VALUES ('` + opID + `', '` + uid + `', 'rename', '{}', 'applied', 'human', 'human',
			'` + bad + `', 0, 0, 0, NULL)`,
	} {
		if _, err := s.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: want a decode error", name)
		}
		for _, leak := range []string{sentinel, "character", "Go value", "Go struct", "json:"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: error %q carries %q", name, err, leak)
			}
		}
	}
	_, err = s.Users().Get(t.Context(), user)
	check("learning steps", err)
	_, err = s.Idempotency().Get(t.Context(), user, "k", domain.Nil.Time())
	check("idempotency headers", err)
	_, err = s.TagOperations().Get(t.Context(), user, op)
	check("tag operation snapshot", err)
	// The result column goes through the same helper.
	if _, err := s.DB().Exec(`UPDATE tag_operations SET before_snapshot = '{}', result = '` + bad + `'`); err != nil {
		t.Fatal(err)
	}
	_, err = s.TagOperations().Get(t.Context(), user, op)
	check("tag operation result", err)
}
