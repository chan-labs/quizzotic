// SPDX-License-Identifier: Apache-2.0

package admin

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/auth"
	"github.com/chan-labs/quizzotic/internal/domain"
	"github.com/chan-labs/quizzotic/internal/store/driver"
	"github.com/chan-labs/quizzotic/internal/testsupport/fakebucket"
)

const adminPack = `
version: 1
problems:
  - {key: p, type: open, prompt: "Admin seeded?", payload: {reference_answer: yes}}
quizzes:
  - {key: q, title: Admin quiz, problems: [p]}
`

func seededDB(t *testing.T, users int) (url, file string, ids []domain.ID) {
	t.Helper()
	file = filepath.Join(t.TempDir(), "seed.db")
	url = "sqlite://" + file
	if code, _, errs := run(t, "migrate", "--storage-url", url); code != 0 {
		t.Fatalf("migrate: %s", errs)
	}
	st, err := driver.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	g := domain.NewIDGenerator(domain.SystemClock{})
	for range users {
		id := g.New()
		u := auth.User{ID: id, DisplayName: "u", Email: "u@example.com", CreatedAt: time.Now()}
		if err := st.Users().Create(t.Context(), u); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return url, file, ids
}

func count(t *testing.T, file, q string) int {
	t.Helper()
	db, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSeedFileDefaultsToTheOnlyUserAndIsIdempotent(t *testing.T) {
	url, file, ids := seededDB(t, 1)
	src := filepath.Join(t.TempDir(), "pack.yaml")
	writeFile(t, src, adminPack)

	for i := range 2 {
		code, out, errs := run(t, "seed", src, "--storage-url", url)
		if code != 0 {
			t.Fatalf("run %d: exit %d: %s", i+1, code, errs)
		}
		want := "created 1, updated 0, unchanged 0"
		if i == 1 {
			want = "created 0, updated 0, unchanged 1"
		}
		if !strings.Contains(out, want) || !strings.Contains(out, ids[0].String()) {
			t.Fatalf("run %d output = %q", i+1, out)
		}
	}
	if n := count(t, file, `SELECT count(*) FROM problem_versions`); n != 1 {
		t.Errorf("versions = %d, want 1", n)
	}
	if n := count(t, file, `SELECT count(*) FROM problems WHERE created_by_kind = 'system'`); n != 1 {
		t.Errorf("system problems = %d, want 1", n)
	}
}

func TestSeedBuiltinWithOwnerFlag(t *testing.T) {
	url, file, ids := seededDB(t, 2)
	// Two users: the owner must be named.
	if code, _, errs := run(t, "seed", "builtin:fsrs-basics", "--storage-url", url); code == 0 || !strings.Contains(errs, "--owner") {
		t.Fatalf("ambiguous owner: code=%d stderr=%q", code, errs)
	}
	code, _, errs := run(t, "seed", "--owner", ids[1].String(), "builtin:fsrs-basics", "--storage-url", url)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if n := count(t, file, `SELECT count(*) FROM problems WHERE owner_id = '`+ids[1].String()+`'`); n == 0 {
		t.Error("nothing seeded for the named owner")
	}
	if n := count(t, file, `SELECT count(*) FROM problems WHERE owner_id = '`+ids[0].String()+`'`); n != 0 {
		t.Errorf("%d problems seeded for the other user", n)
	}
}

func TestSeedErrors(t *testing.T) {
	url, _, _ := seededDB(t, 1)
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	writeFile(t, bad, "version: 1\nproblems:\n  - {type: open}\n")
	for name, tc := range map[string]struct {
		args []string
		code int
		want string
	}{
		"no source":       {[]string{"--storage-url", url}, 2, "usage"},
		"two sources":     {[]string{"a.yaml", "b.yaml", "--storage-url", url}, 2, "usage"},
		"missing file":    {[]string{"/nonexistent/x.yaml", "--storage-url", url}, 1, "no such file"},
		"unknown builtin": {[]string{"builtin:nope", "--storage-url", url}, 1, "no built-in pack"},
		"invalid file":    {[]string{bad, "--storage-url", url}, 1, "key: required"},
		"bad owner":       {[]string{"builtin:fsrs-basics", "--owner", "zzz", "--storage-url", url}, 1, "not a user ID"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, errs := run(t, append([]string{"seed"}, tc.args...)...)
			if code != tc.code || !strings.Contains(errs, tc.want) {
				t.Fatalf("code=%d stderr=%q, want %d / %q", code, errs, tc.code, tc.want)
			}
		})
	}
}

func TestSeedNoUsers(t *testing.T) {
	url, _, _ := seededDB(t, 0)
	if code, _, errs := run(t, "seed", "builtin:fsrs-basics", "--storage-url", url); code == 0 || !strings.Contains(errs, "no users yet") {
		t.Fatalf("code=%d stderr=%q", code, errs)
	}
}

// A pack with pictures fails without a bucket, writing nothing, and loads with
// the images block of the config.
func TestSeedImagePack(t *testing.T) {
	url, file, _ := seededDB(t, 1)
	code, _, errs := run(t, "seed", "builtin:art-architecture", "--storage-url", url)
	if code != 1 || !strings.Contains(errs, "images cannot be uploaded") {
		t.Fatalf("without a bucket: exit %d: %s", code, errs)
	}
	if n := count(t, file, `SELECT count(*) FROM problems`) + count(t, file, `SELECT count(*) FROM tags`); n != 0 {
		t.Fatalf("%d rows written", n)
	}

	o := fakebucket.Start(t).Options()
	cfg := filepath.Join(t.TempDir(), "q.yaml")
	writeFile(t, cfg, fmt.Sprintf("auth: {issuers: [{name: test, issuer: \"https://auth.example.com\", audience: a, scopes: [openid], clients: [{id: a, kind: human}]}]}\n"+
		"storage: {url: %q}\nimages: {bucket: %s, endpoint: %q, region: %s, access_key_id: %s, secret_access_key: %s}\n",
		url, o.Bucket, o.Endpoint, o.Region, o.AccessKeyID, o.SecretAccessKey))
	code, out, errs := run(t, "seed", "builtin:art-architecture", "--config", cfg)
	if code != 0 || !strings.Contains(out, "created 16") {
		t.Fatalf("with a bucket: exit %d: %s%s", code, out, errs)
	}
	if n := count(t, file, `SELECT count(*) FROM images WHERE state = 'ready' AND created_by_kind = 'system'`); n != 17 {
		t.Errorf("%d images", n)
	}
}

// With --storage-url the config file is not read: the bucket comes from the
// environment.
func TestSeedImagePackWithStorageURL(t *testing.T) {
	url, file, _ := seededDB(t, 1)
	seedPack := func() (int, string, string) {
		return run(t, "seed", "builtin:art-architecture", "--storage-url", url)
	}
	fake := fakebucket.Start(t)

	// A half-set environment is an error that names what is missing.
	t.Setenv("QUIZZOTIC_IMAGES_BUCKET", fakebucket.Name)
	if code, _, errs := seedPack(); code != 1 || !strings.Contains(errs, "images.endpoint") {
		t.Fatalf("half-set: exit %d: %s", code, errs)
	}
	t.Setenv("QUIZZOTIC_IMAGES_BUCKET", "")
	if code, _, errs := seedPack(); code != 1 || !strings.Contains(errs, "no image bucket") && !strings.Contains(errs, "images cannot be uploaded") {
		t.Fatalf("without a bucket: exit %d: %s", code, errs)
	}
	if n := count(t, file, `SELECT count(*) FROM problems`); n != 0 {
		t.Fatalf("%d problems written", n)
	}

	bucketEnv(t, fake, "seeded/")
	code, out, errs := seedPack()
	if code != 0 || !strings.Contains(out, "created 16") {
		t.Fatalf("with a bucket: exit %d: %s%s", code, out, errs)
	}
	if objects, _, _ := fake.Counts(); objects != 17 || count(t, file, `SELECT count(*) FROM images WHERE state = 'ready'`) != 17 {
		t.Errorf("%d files in the bucket", objects)
	}
}
