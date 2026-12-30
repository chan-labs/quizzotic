// SPDX-License-Identifier: Apache-2.0

// Package fakebucket is an in-memory S3-compatible service for tests, with
// switches for the failures a real one has. It does not check signatures.
//
// It is test support only: production code must not import it.
package fakebucket

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/chan-labs/quizzotic/internal/bucket"
)

// Name is the bucket the service holds.
const Name = "pics"

// Fake is a running service.
type Fake struct {
	URL string

	mu       sync.Mutex
	objects  map[string][]byte
	down     bool
	truncate bool
	puts     int
	gets     int
}

// Start runs a Fake until the test ends.
func Start(t testing.TB) *Fake {
	t.Helper()
	f := &Fake{objects: map[string][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

// Options are the client settings for the service.
func (f *Fake) Options() bucket.Options {
	return bucket.Options{Endpoint: f.URL, Region: "us-east-1", Bucket: Name, PathStyle: true,
		AccessKeyID: "test-access-key-id", SecretAccessKey: "test-secret-access-key"}
}

// ServeHTTP handles path-style PUT, GET and DELETE of one object.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/"+Name+"/")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	switch r.Method {
	case http.MethodPut:
		f.puts++
		f.objects[key] = body
	case http.MethodGet:
		f.gets++
		data, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "<Error><Code>NoSuchKey</Code></Error>")
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if f.truncate {
			// Announce the whole object, send half: the connection drops.
			data = data[:len(data)/2]
		}
		_, _ = w.Write(data)
	case http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// SetDown makes every request fail with 503.
func (f *Fake) SetDown(down bool) { f.set(func() { f.down = down }) }

// SetTruncate makes downloads stop half way.
func (f *Fake) SetTruncate(on bool) { f.set(func() { f.truncate = on }) }

// Remove loses one object.
func (f *Fake) Remove(key string) { f.set(func() { delete(f.objects, key) }) }

// Object returns the bytes stored under key.
func (f *Fake) Object(key string) (data []byte, ok bool) {
	f.set(func() { data, ok = f.objects[key] })
	return data, ok
}

// Counts returns the objects held and the PUT and GET requests answered.
func (f *Fake) Counts() (objects, puts, gets int) {
	f.set(func() { objects, puts, gets = len(f.objects), f.puts, f.gets })
	return objects, puts, gets
}

func (f *Fake) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}
