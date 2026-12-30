// SPDX-License-Identifier: Apache-2.0

package bucket_test

import (
	"io"
	"os"
	"testing"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/bucket/buckettest"
)

// liveOptions reads the bucket under test from the environment. Without one the
// test skips, unless QUIZZOTIC_REQUIRE_BUCKET=1 (set in CI), when it fails.
func liveOptions(t *testing.T) bucket.Options {
	t.Helper()
	o := bucket.Options{
		Endpoint:        os.Getenv("QUIZZOTIC_TEST_BUCKET_ENDPOINT"),
		Region:          os.Getenv("QUIZZOTIC_TEST_BUCKET_REGION"),
		Bucket:          os.Getenv("QUIZZOTIC_TEST_BUCKET_NAME"),
		Prefix:          "test/",
		PathStyle:       true,
		AccessKeyID:     os.Getenv("QUIZZOTIC_TEST_BUCKET_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("QUIZZOTIC_TEST_BUCKET_SECRET_ACCESS_KEY"),
	}
	if o.Endpoint == "" {
		if os.Getenv("QUIZZOTIC_REQUIRE_BUCKET") == "1" {
			t.Fatal("QUIZZOTIC_REQUIRE_BUCKET=1 but QUIZZOTIC_TEST_BUCKET_ENDPOINT is not set")
		}
		t.Skip("set QUIZZOTIC_TEST_BUCKET_* to run against a real bucket")
	}
	return o
}

func TestLiveBucket(t *testing.T) {
	buckettest.Run(t, liveOptions(t))
}

// TestLivePersistence is run twice around a restart of the service:
// QUIZZOTIC_TEST_BUCKET_PERSIST=write before it and =read after it.
func TestLivePersistence(t *testing.T) {
	mode := os.Getenv("QUIZZOTIC_TEST_BUCKET_PERSIST")
	if mode == "" {
		t.Skip("QUIZZOTIC_TEST_BUCKET_PERSIST is not set")
	}
	c, err := bucket.New(liveOptions(t))
	if err != nil {
		t.Fatal(err)
	}
	buckettest.WaitReady(t.Context(), t, c)
	const key, want = "persisted", "survives a restart"
	switch mode {
	case "write":
		if err := c.Put(t.Context(), key, []byte(want), "text/plain"); err != nil {
			t.Fatal(err)
		}
	case "read":
		obj, err := c.Get(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = obj.Body.Close() }()
		if got, err := io.ReadAll(obj.Body); err != nil || string(got) != want {
			t.Fatalf("after restart: %q, %v", got, err)
		}
		if err := c.Delete(t.Context(), key); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown mode %q", mode)
	}
}
