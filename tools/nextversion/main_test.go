// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestLevelFor(t *testing.T) {
	cases := []struct {
		name string
		pr   PR
		want Level
	}{
		{"no labels defaults to minor", PR{Author: "alice", AuthorType: "User"}, LevelMinor},
		{"patch label", PR{Labels: []string{"patch"}}, LevelPatch},
		{"minor label", PR{Labels: []string{"minor"}}, LevelMinor},
		{"major label", PR{Labels: []string{"major"}}, LevelMajor},
		{"highest label wins", PR{Labels: []string{"patch", "major", "minor"}}, LevelMajor},
		{"patch and minor is minor", PR{Labels: []string{"patch", "minor"}}, LevelMinor},
		{"no-release wins over major", PR{Labels: []string{"major", "no-release"}}, LevelNone},
		{"no-release alone", PR{Labels: []string{"no-release"}}, LevelNone},
		{"no-release wins for a bot", PR{Labels: []string{"no-release"}, AuthorType: "Bot"}, LevelNone},
		{"unrelated labels ignored", PR{Labels: []string{"documentation", "bug"}}, LevelMinor},
		{"bot by type defaults to patch", PR{Author: "dependabot[bot]", AuthorType: "Bot"}, LevelPatch},
		{"bot by login suffix defaults to patch", PR{Author: "renovate[bot]"}, LevelPatch},
		{"bot with minor label gets minor", PR{AuthorType: "Bot", Labels: []string{"minor"}}, LevelMinor},
		{"bot with dependencies label only is patch", PR{AuthorType: "Bot", Labels: []string{"dependencies", "patch"}}, LevelPatch},
		{"labels are case and space insensitive", PR{Labels: []string{" Major "}}, LevelMajor},
		{"label-like substring is not a label", PR{Labels: []string{"majority", "no-release-notes"}}, LevelMinor},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := LevelFor(c.pr); got != c.want {
				t.Errorf("LevelFor = %v, want %v", got, c.want)
			}
		})
	}
}

func TestLevelForAll(t *testing.T) {
	skip := PR{Labels: []string{"no-release"}}
	patch := PR{Labels: []string{"patch"}}
	major := PR{Labels: []string{"major"}}
	if got := LevelForAll(nil); got != LevelNone {
		t.Errorf("no PRs = %v, want none", got)
	}
	if got := LevelForAll([]PR{skip, skip}); got != LevelNone {
		t.Errorf("all skipped = %v, want none", got)
	}
	if got := LevelForAll([]PR{skip, patch}); got != LevelPatch {
		t.Errorf("skip+patch = %v, want patch", got)
	}
	if got := LevelForAll([]PR{patch, major, skip}); got != LevelMajor {
		t.Errorf("patch+major = %v, want major", got)
	}
}

func TestBump(t *testing.T) {
	cases := []struct {
		from  string
		level Level
		want  string
	}{
		{"v0.5.0", LevelMinor, "v0.6.0"},
		{"v0.6.0", LevelMinor, "v0.7.0"},
		{"v0.5.3", LevelMinor, "v0.6.0"},
		{"v0.5.0", LevelPatch, "v0.5.1"},
		{"v0.5.7", LevelMajor, "v1.0.0"},
		{"v1.4.2", LevelMajor, "v2.0.0"},
		{"v1.4.2", LevelMinor, "v1.5.0"},
		{"v1.4.2", LevelPatch, "v1.4.3"},
		{"v0.9.9", LevelMinor, "v0.10.0"},
	}
	for _, c := range cases {
		v, ok := ParseTag(c.from)
		if !ok {
			t.Fatalf("ParseTag(%q) failed", c.from)
		}
		got, err := Bump(v, c.level)
		if err != nil || got.String() != c.want {
			t.Errorf("Bump(%s, %v) = %v, %v; want %s", c.from, c.level, got, err, c.want)
		}
	}
	if _, err := Bump(Version{}, LevelNone); err == nil {
		t.Error("Bump with no level should fail")
	}
}

func TestLatest(t *testing.T) {
	tags := []string{"v0.1", "v0.2.0", "v0.10.0", "v0.9.0", "v0.3.1", "v0.11.0-rc.1", "latest", "v1.0", "v01.2.3"}
	got, err := Latest(tags)
	if err != nil || got.String() != "v0.10.0" {
		t.Errorf("Latest = %v, %v; want v0.10.0 (numeric, not lexical, order; pre-releases and odd tags ignored)", got, err)
	}
	if _, err := Latest([]string{"v0.1", "foo"}); err == nil {
		t.Error("Latest with no semver tag should fail")
	}
}

func TestRun(t *testing.T) {
	do := func(stdin string, args ...string) (string, error) {
		var out bytes.Buffer
		err := run(args, strings.NewReader(stdin), &out)
		return out.String(), err
	}

	out, err := do("v0.1\nv0.5.0\nv0.4.0\n", "latest")
	if err != nil || out != "v0.5.0\n" {
		t.Errorf("latest: %q, %v", out, err)
	}

	out, err = do(`[{"number":1,"labels":[],"author":"alice","author_type":"User"}]`, "next", "-latest", "v0.5.0")
	if err != nil || out != "release=true\nlevel=minor\nversion=v0.6.0\n" {
		t.Errorf("default minor: %q, %v", out, err)
	}

	out, err = do(`[{"number":2,"labels":["dependencies"],"author":"dependabot[bot]","author_type":"Bot"},{"number":3,"labels":["no-release"],"author":"alice","author_type":"User"}]`, "next", "-latest", "v0.5.0")
	if err != nil || out != "release=true\nlevel=patch\nversion=v0.5.1\n" {
		t.Errorf("bot patch next to a no-release PR: %q, %v", out, err)
	}

	out, err = do(`[{"number":4,"labels":["no-release"],"author":"alice","author_type":"User"}]`, "next", "-latest", "v0.5.0")
	if err != nil || !strings.HasPrefix(out, "release=false\nreason=") || strings.Contains(out, "version=") {
		t.Errorf("no-release: %q, %v", out, err)
	}

	out, err = do(`[]`, "next", "-latest", "v0.5.0")
	if err != nil || !strings.HasPrefix(out, "release=false\nreason=no merged pull request") {
		t.Errorf("no PR: %q, %v", out, err)
	}

	for _, bad := range [][]string{{}, {"nope"}, {"next"}, {"next", "-latest", "main"}} {
		if _, err := do(`[]`, bad...); err == nil {
			t.Errorf("args %v should fail", bad)
		}
	}
	if _, err := do(`not json`, "next", "-latest", "v0.5.0"); err == nil {
		t.Error("bad JSON should fail")
	}
}
