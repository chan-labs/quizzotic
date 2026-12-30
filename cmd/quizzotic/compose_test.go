// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/chan-labs/quizzotic/internal/config"
)

// The compose example's Quizzotic settings load and point at the key, bucket
// and region its Garage service creates, which publishes no port.
func TestComposeBucketSettings(t *testing.T) {
	read := func(path string) []byte {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	env := map[string]string{
		"QUIZZOTIC_HOST": "quizzotic.example.com", "POCKET_ID_HOST": "auth.example.com",
		"GARAGE_ACCESS_KEY_ID": "test-access-key-id", "GARAGE_SECRET_ACCESS_KEY": "test-secret-access-key",
	}
	var compose struct {
		Services map[string]struct {
			Ports       []string          `yaml:"ports"`
			Environment map[string]string `yaml:"environment"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal(read("../../deploy/docker-compose.yaml"), &compose); err != nil {
		t.Fatal(err)
	}
	// Enough of compose's interpolation for this file: ${VAR}, ${VAR:-x}, ${VAR:?x}.
	expand := func(s string) string {
		return os.Expand(s, func(ref string) string {
			name, fallback, _ := strings.Cut(ref, ":")
			if v, ok := env[name]; ok {
				return v
			}
			after, _ := strings.CutPrefix(fallback, "-")
			return after
		})
	}
	var environ []string
	for k, v := range compose.Services["quizzotic"].Environment {
		environ = append(environ, k+"="+expand(v))
	}
	cfg, err := config.Parse(read("../../deploy/quizzotic.yaml"), environ)
	if err != nil {
		t.Fatal(err)
	}
	garage := compose.Services["garage"]
	g := func(k string) string { return expand(garage.Environment[k]) }
	im := cfg.Images
	if im.Bucket == "" || im.Bucket != g("GARAGE_DEFAULT_BUCKET") || im.Endpoint != "http://garage:3900" ||
		string(im.AccessKeyID) != g("GARAGE_DEFAULT_ACCESS_KEY") || string(im.SecretAccessKey) != g("GARAGE_DEFAULT_SECRET_KEY") ||
		!strings.Contains(string(read("../../deploy/garage.toml")), `s3_region = "`+im.Region+`"`) {
		t.Errorf("quizzotic images = %+v, garage = %v", im, garage.Environment)
	}
	if len(garage.Ports) != 0 {
		t.Errorf("garage publishes ports %v", garage.Ports)
	}
}
