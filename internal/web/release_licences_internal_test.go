// SPDX-License-Identifier: Apache-2.0

package web

import (
	"io/fs"
	"os"
	"path"
	"testing"

	"gopkg.in/yaml.v3"
)

// Release archives carry each embedded font's licence as its own file.
func TestReleaseArchivesShipFontLicences(t *testing.T) {
	raw, err := os.ReadFile("../../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Archives []struct {
			ID    string      `yaml:"id"`
			Files []yaml.Node `yaml:"files"`
		} `yaml:"archives"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil || len(cfg.Archives) == 0 {
		t.Fatalf("no archives in .goreleaser.yaml: %v", err)
	}
	fonts, err := fs.ReadDir(staticFS, "static/fonts")
	if err != nil || len(fonts) == 0 {
		t.Fatalf("no embedded fonts: %v", err)
	}
	for _, a := range cfg.Archives {
		got := map[string]string{} // source to the directory it lands in
		for _, n := range a.Files {
			var f struct {
				Src   string `yaml:"src"`
				Dst   string `yaml:"dst"`
				Strip bool   `yaml:"strip_parent"`
			}
			if n.Kind == yaml.MappingNode {
				if err := n.Decode(&f); err != nil {
					t.Fatal(err)
				}
				if f.Strip {
					got[f.Src] = f.Dst
				}
			}
		}
		for _, font := range fonts {
			src := path.Join("internal/web/static/fonts", font.Name(), "OFL.txt")
			if _, err := os.Stat("../../" + src); err != nil {
				t.Errorf("%s has no licence: %v", font.Name(), err)
			}
			if want := path.Join("licenses", font.Name()); got[src] != want {
				t.Errorf("archive %q ships %s to %q, want %q", a.ID, src, got[src], want)
			}
		}
	}
}
