// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chan-labs/quizzotic/internal/bucket"
	"github.com/chan-labs/quizzotic/internal/bucket/buckettest"
)

func standIn(t *testing.T) *Server {
	t.Helper()
	return &Server{
		Dir: t.TempDir(), Bucket: "pics", Region: "garage",
		AccessKeyID: "test-access-key-id", SecretAccessKey: "test-secret-access-key",
	}
}

// The real client passes the bucket suite against the stand-in.
func TestClientAgainstStandIn(t *testing.T) {
	s := standIn(t)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	buckettest.Run(t, bucket.Options{
		Endpoint: srv.URL, Region: s.Region, Bucket: s.Bucket, PathStyle: true, Prefix: "quiz/",
		AccessKeyID: s.AccessKeyID, SecretAccessKey: s.SecretAccessKey,
	})
}

// The stand-in's verifier agrees with AWS's published "GET Object" and "PUT
// Object" examples, and notices any change to what was signed.
func TestVerifyPublishedVectors(t *testing.T) {
	s := &Server{
		Region: "us-east-1", AccessKeyID: "AKIAIOSFODNN7EXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Now:             func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) },
	}
	for _, c := range []struct {
		method, path, body, signed, signature string
		headers                               map[string]string
	}{
		{
			method: http.MethodGet, path: "/test.txt",
			signed:    "host;range;x-amz-content-sha256;x-amz-date",
			signature: "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
			headers: map[string]string{
				"Range":                "bytes=0-9",
				"X-Amz-Content-Sha256": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
			},
		},
		{
			method: http.MethodPut, path: "/test%24file.text", body: "Welcome to Amazon S3.",
			signed:    "date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
			signature: "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
			headers: map[string]string{
				"Date":                 "Fri, 24 May 2013 00:00:00 GMT",
				"X-Amz-Storage-Class":  "REDUCED_REDUNDANCY",
				"X-Amz-Content-Sha256": "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			},
		},
	} {
		req := httptest.NewRequestWithContext(t.Context(), c.method, "https://examplebucket.s3.amazonaws.com"+c.path, strings.NewReader(c.body))
		req.RequestURI = c.path
		req.Header.Set("X-Amz-Date", "20130524T000000Z")
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request,"+
			"SignedHeaders="+c.signed+",Signature="+c.signature)
		if code := s.verify(req, []byte(c.body)); code != "" {
			t.Errorf("%s %s: %s", c.method, c.path, code)
		}
		if code := s.verify(req, []byte(c.body+"x")); code != "XAmzContentSHA256Mismatch" {
			t.Errorf("%s with another body: %q", c.method, code)
		}
		req.RequestURI += "x"
		if code := s.verify(req, []byte(c.body)); code != "SignatureDoesNotMatch" {
			t.Errorf("%s with another path: %q", c.method, code)
		}
	}
}

func TestRefusesUnsigned(t *testing.T) {
	w := httptest.NewRecorder()
	standIn(t).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/pics/k", nil))
	if w.Code != http.StatusForbidden {
		t.Errorf("status %d", w.Code)
	}
}
