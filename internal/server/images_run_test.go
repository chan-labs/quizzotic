// SPDX-License-Identifier: Apache-2.0

package server_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/chan-labs/quizzotic/internal/config"
	"github.com/chan-labs/quizzotic/internal/testsupport/serverrun"
)

// With a bucket configured the server starts, seeds and reports ready without
// contacting it, so a bucket outage never stops reviews.
func TestServeDoesNotContactBucket(t *testing.T) {
	var calls atomic.Int64
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(s3.Close)
	idp := newFakeIDP(t)

	data, err := os.ReadFile("../../quizzotic.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(data, []string{
		"QUIZZOTIC_IMAGES_BUCKET=pics",
		"QUIZZOTIC_IMAGES_ENDPOINT=" + s3.URL,
		"QUIZZOTIC_IMAGES_REGION=us-east-1",
		"QUIZZOTIC_IMAGES_ACCESS_KEY_ID=test-access-key-id",
		"QUIZZOTIC_IMAGES_SECRET_ACCESS_KEY=test-secret-access-key",
		"QUIZZOTIC_AUTH_ISSUERS_0_ISSUER=" + idp.srv.URL,
		"QUIZZOTIC_STORAGE_URL=sqlite://" + filepath.Join(t.TempDir(), "q.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := serverrun.Start(t, cfg)
	for _, p := range []string{"/healthz", "/readyz"} {
		resp, err := srv.Client.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d", p, resp.StatusCode)
		}
	}
	srv.Stop()
	if n := calls.Load(); n != 0 {
		t.Errorf("bucket was contacted %d times", n)
	}
}
