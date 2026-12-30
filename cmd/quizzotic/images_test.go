// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `quizzotic serve` refuses a bucket without its endpoint, region or keys,
// before it listens, and names what is missing without repeating any key.
func TestServeRefusesIncompleteBucket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quizzotic.yaml")
	if err := os.WriteFile(path, []byte(`
server: {listen: "127.0.0.1:0", public_url: "http://localhost:8089"}
storage: {url: "sqlite://`+filepath.ToSlash(filepath.Join(t.TempDir(), "q.db"))+`"}
auth:
  issuers:
    - {name: "idp", issuer: "http://localhost:1/idp", audience: "quizzotic", scopes: ["openid"]}
images: {bucket: "pics"}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	all := map[string]string{
		"endpoint":          "https://s3.example.com",
		"region":            "us-east-1",
		"access_key_id":     "test-access-key-id",
		"secret_access_key": "test-secret-access-key",
	}
	for missing := range all {
		t.Run(missing, func(t *testing.T) {
			for key, value := range all {
				if key == missing {
					value = ""
				}
				t.Setenv("QUIZZOTIC_IMAGES_"+strings.ToUpper(key), value)
			}
			var out, errb bytes.Buffer
			if code := run([]string{"serve", "--config", path}, &out, &errb); code != 1 {
				t.Fatalf("exit %d, stderr %q", code, errb.String())
			}
			if !strings.Contains(errb.String(), "images."+missing+": required") ||
				strings.Contains(errb.String(), "listening") ||
				strings.Contains(errb.String(), "test-access-key-id") ||
				strings.Contains(errb.String(), "test-secret-access-key") {
				t.Errorf("stderr = %q", errb.String())
			}
		})
	}
}
