// SPDX-License-Identifier: Apache-2.0

// Package buckettest is the behaviour suite a bucket service must pass for
// Quizzotic. It runs against the development stand-in and against Garage.
package buckettest

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
)

// Run puts, gets and deletes real objects in the bucket o describes, and
// checks the two kinds of failure. It removes what it writes.
func Run(t *testing.T, o bucket.Options) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	c := client(t, o)
	name := "buckettest/" + rand.Text()
	// A second key with characters that must be percent-encoded.
	odd := name + "/a b+c$d=e&f%g~h.ü"
	WaitReady(ctx, t, c)

	data := bytes.Repeat([]byte("quizzotic\x00"), 100_000)
	for _, key := range []string{name, odd} {
		t.Cleanup(func() { _ = c.Delete(context.WithoutCancel(ctx), key) })
		if err := c.Put(ctx, key, data, "image/png"); err != nil {
			t.Fatalf("Put: %v", err)
		}
		if got := read(ctx, t, c, key); !bytes.Equal(got, data) {
			t.Fatalf("Get returned %d bytes, want the %d written", len(got), len(data))
		}
	}
	if err := c.Put(ctx, name, []byte("replaced"), "image/png"); err != nil {
		t.Fatalf("Put over an object: %v", err)
	}
	if got := read(ctx, t, c, name); string(got) != "replaced" {
		t.Fatalf("Get after replace = %q", got)
	}

	for _, key := range []string{name, odd} {
		if err := c.Delete(ctx, key); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, err := c.Get(ctx, key); !errors.Is(err, bucket.ErrNotFound) || errors.Is(err, bucket.ErrUnavailable) {
			t.Fatalf("Get after Delete: %v, want ErrNotFound", err)
		}
	}
	if err := c.Delete(ctx, name); err != nil {
		t.Fatalf("Delete of a missing object: %v", err)
	}

	for what, change := range map[string]func(*bucket.Options){
		"wrong secret key": func(o *bucket.Options) { o.SecretAccessKey += "0" },
		"unknown bucket":   func(o *bucket.Options) { o.Bucket += "-absent" },
	} {
		bad := o
		change(&bad)
		b := client(t, bad)
		_, getErr := b.Get(ctx, name)
		for op, err := range map[string]error{
			"Put": b.Put(ctx, name, data, "image/png"), "Get": getErr, "Delete": b.Delete(ctx, name),
		} {
			if !errors.Is(err, bucket.ErrUnavailable) || errors.Is(err, bucket.ErrNotFound) {
				t.Errorf("%s with %s: %v, want ErrUnavailable", op, what, err)
			}
		}
	}
}

// WaitReady waits for a service that is still starting: until it answers that
// a key never written is not there.
func WaitReady(ctx context.Context, t *testing.T, c bucket.Bucket) {
	t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		_, err := c.Get(ctx, "buckettest/never-written")
		if errors.Is(err, bucket.ErrNotFound) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("bucket not ready: %v", err)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func client(t *testing.T, o bucket.Options) *bucket.Client {
	t.Helper()
	c, err := bucket.New(o)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func read(ctx context.Context, t *testing.T, c bucket.Bucket, key string) []byte {
	t.Helper()
	obj, err := c.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = obj.Body.Close() }()
	b, err := io.ReadAll(obj.Body)
	if err != nil {
		t.Fatalf("read object: %v", err)
	}
	if obj.Size != int64(len(b)) {
		t.Fatalf("Size = %d, read %d bytes", obj.Size, len(b))
	}
	return b
}
