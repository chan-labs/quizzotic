// SPDX-License-Identifier: Apache-2.0

package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const baseIssuer = "auth: {issuers: [{name: idp}]}\n"

const fullImages = baseIssuer + `
images:
  bucket: "pics"
  endpoint: "https://s3.example.com"
  region: "auto"
  path_style: false
  prefix: "quiz/"
  access_key_id: "test-access-key-id"
  secret_access_key: "test-secret-access-key"
  max_bytes: 1024
  quota_bytes: 3000000000
`

func TestImagesDefaults(t *testing.T) {
	t.Parallel()
	cfg, err := Parse([]byte(baseIssuer), []string{})
	if err != nil {
		t.Fatal(err)
	}
	want := Images{PathStyle: true, MaxBytes: 5242880, QuotaBytes: 524288000}
	if cfg.Images != want {
		t.Errorf("images = %#v, want %#v", cfg.Images, want)
	}
}

func TestImagesFileAndEnv(t *testing.T) {
	t.Parallel()
	cfg, err := Parse([]byte(fullImages), []string{})
	if err != nil {
		t.Fatal(err)
	}
	im := cfg.Images
	if im.Bucket != "pics" || im.PathStyle || im.Prefix != "quiz/" || string(im.SecretAccessKey) != "test-secret-access-key" ||
		im.MaxBytes != 1024 || im.QuotaBytes != 3000000000 {
		t.Errorf("images = %+v", im)
	}

	cfg, err = Parse([]byte(baseIssuer), []string{
		"QUIZZOTIC_IMAGES_BUCKET=b", "QUIZZOTIC_IMAGES_ENDPOINT=http://s3.example.com:3900",
		"QUIZZOTIC_IMAGES_REGION=r", "QUIZZOTIC_IMAGES_PATH_STYLE=false", "QUIZZOTIC_IMAGES_PREFIX=p/",
		"QUIZZOTIC_IMAGES_ACCESS_KEY_ID=id", "QUIZZOTIC_IMAGES_SECRET_ACCESS_KEY=key",
		"QUIZZOTIC_IMAGES_MAX_BYTES=20971520", "QUIZZOTIC_IMAGES_QUOTA_BYTES=4000000000",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := Images{
		Bucket: "b", Endpoint: "http://s3.example.com:3900", Region: "r", Prefix: "p/",
		AccessKeyID: "id", SecretAccessKey: "key", MaxBytes: MaxImageBytes, QuotaBytes: 4000000000,
	}
	if cfg.Images != want {
		t.Errorf("images = %+v", cfg.Images)
	}
}

func TestImagesInvalid(t *testing.T) {
	t.Parallel()
	for env, want := range map[string]string{
		"QUIZZOTIC_IMAGES_ENDPOINT=":                                 "images.endpoint: required",
		"QUIZZOTIC_IMAGES_ENDPOINT=s3.example.com":                   "images.endpoint: must be",
		"QUIZZOTIC_IMAGES_ENDPOINT=https://u:hunter2@s3.example.com": "images.endpoint: must be",
		"QUIZZOTIC_IMAGES_ENDPOINT=https://s3.example.com/pics":      "images.endpoint: must be",
		"QUIZZOTIC_IMAGES_REGION=":                                   "images.region: required",
		"QUIZZOTIC_IMAGES_ACCESS_KEY_ID=":                            "images.access_key_id: required",
		"QUIZZOTIC_IMAGES_SECRET_ACCESS_KEY=":                        "images.secret_access_key: required",
		"QUIZZOTIC_IMAGES_BUCKET=a/b":                                "images.bucket",
		"QUIZZOTIC_IMAGES_PREFIX=/x":                                 "images.prefix",
		"QUIZZOTIC_IMAGES_PREFIX=a/../b":                             "images.prefix",
		"QUIZZOTIC_IMAGES_MAX_BYTES=20971521":                        "images.max_bytes",
		"QUIZZOTIC_IMAGES_MAX_BYTES=0":                               "images.max_bytes",
		"QUIZZOTIC_IMAGES_QUOTA_BYTES=0":                             "images.quota_bytes",
	} {
		_, err := Parse([]byte(fullImages), []string{env})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", env, err, want)
			continue
		}
		for _, secret := range []string{"test-access-key-id", "test-secret-access-key", "hunter2"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: %q in error: %v", env, secret, err)
			}
		}
	}

	// With no bucket the other bucket keys are unused.
	if _, err := Parse([]byte(baseIssuer+"images:\n  endpoint: nonsense\n"), []string{}); err != nil {
		t.Errorf("no bucket: %v", err)
	}
}

func TestImagesKeysRedacted(t *testing.T) {
	t.Parallel()
	cfg, err := Parse([]byte(fullImages), []string{})
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%v %+v %#v %v %+v %#v %s\n", cfg, cfg, cfg, cfg.Images, cfg.Images, cfg.Images, cfg.Images.SecretAccessKey)
	j, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	y, err := yaml.Marshal(cfg.Images)
	if err != nil {
		t.Fatal(err)
	}
	out.Write(j)
	out.Write(y)
	slog.New(slog.NewJSONHandler(&out, nil)).Info("config", "config", cfg, "images", cfg.Images)
	slog.New(slog.NewTextHandler(&out, nil)).Info("config", "config", cfg, "key", cfg.Images.AccessKeyID)
	for _, secret := range []string{"test-access-key-id", "test-secret-access-key"} {
		if strings.Contains(out.String(), secret) {
			t.Errorf("%q in dump:\n%s", secret, out.String())
		}
	}
	if !strings.Contains(out.String(), "[redacted]") {
		t.Errorf("nothing redacted:\n%s", out.String())
	}
}
