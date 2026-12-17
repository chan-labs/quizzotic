// SPDX-License-Identifier: Apache-2.0

// Command nextversion decides the next release version from merged pull
// requests. It is the logic behind .github/workflows/auto-release.yml, kept in
// Go so it can be unit tested. It uses only the standard library.
//
//	nextversion latest            reads git tags on stdin, prints the highest vMAJOR.MINOR.PATCH
//	nextversion next -latest vX.Y.Z   reads a JSON array of merged PRs on stdin, prints key=value lines
//
// Rules, per PR: the label no-release skips it; otherwise the highest of the
// labels major, minor and patch wins; otherwise a bot author means patch;
// otherwise minor. Across PRs the highest level wins, and the release is
// skipped when every PR is skipped (or there are none).
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

// Level is a semver bump level. A larger value is a bigger bump.
type Level int

const (
	LevelNone Level = iota // no release
	LevelPatch
	LevelMinor
	LevelMajor
)

func (l Level) String() string {
	switch l {
	case LevelPatch:
		return "patch"
	case LevelMinor:
		return "minor"
	case LevelMajor:
		return "major"
	case LevelNone:
	}
	return "none"
}

// PR is one merged pull request, as the workflow collects it.
type PR struct {
	Number     int      `json:"number"`
	Labels     []string `json:"labels"`
	Author     string   `json:"author"`
	AuthorType string   `json:"author_type"` // GitHub user type: "User", "Bot", ...
}

func (p PR) isBot() bool {
	return strings.EqualFold(p.AuthorType, "bot") || strings.HasSuffix(strings.ToLower(p.Author), "[bot]")
}

// LevelFor returns the bump level one PR asks for, LevelNone for no-release.
func LevelFor(p PR) Level {
	level := LevelNone
	for _, raw := range p.Labels {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "no-release":
			return LevelNone // wins over everything
		case "major":
			level = max(level, LevelMajor)
		case "minor":
			level = max(level, LevelMinor)
		case "patch":
			level = max(level, LevelPatch)
		}
	}
	switch {
	case level != LevelNone:
		return level
	case p.isBot():
		return LevelPatch
	default:
		return LevelMinor
	}
}

// LevelForAll returns the highest level over prs (LevelNone if none asks for a release).
func LevelForAll(prs []PR) Level {
	level := LevelNone
	for _, p := range prs {
		level = max(level, LevelFor(p))
	}
	return level
}

// Version is a MAJOR.MINOR.PATCH release version.
type Version struct{ Major, Minor, Patch int }

var tagRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// ParseTag parses a strict vMAJOR.MINOR.PATCH tag. Pre-release tags and
// two-part tags such as the old v0.1 do not match.
func ParseTag(tag string) (Version, bool) {
	m := tagRE.FindStringSubmatch(tag)
	if m == nil {
		return Version{}, false
	}
	n := func(s string) int { v, _ := strconv.Atoi(s); return v }
	return Version{n(m[1]), n(m[2]), n(m[3])}, true
}

func (v Version) String() string { return fmt.Sprintf("v%d.%d.%d", v.Major, v.Minor, v.Patch) }

func (v Version) less(o Version) bool {
	if v.Major != o.Major {
		return v.Major < o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor < o.Minor
	}
	return v.Patch < o.Patch
}

// Latest returns the highest strict semver tag in tags.
func Latest(tags []string) (Version, error) {
	var best Version
	found := false
	for _, t := range tags {
		v, ok := ParseTag(strings.TrimSpace(t))
		if ok && (!found || best.less(v)) {
			best, found = v, true
		}
	}
	if !found {
		return Version{}, errors.New("no vMAJOR.MINOR.PATCH tag found")
	}
	return best, nil
}

// Bump returns v raised by level. Standard semver, also while major is 0:
// minor 0.5.0 -> 0.6.0, patch 0.5.0 -> 0.5.1, major 0.5.0 -> 1.0.0.
func Bump(v Version, level Level) (Version, error) {
	switch level {
	case LevelMajor:
		return Version{v.Major + 1, 0, 0}, nil
	case LevelMinor:
		return Version{v.Major, v.Minor + 1, 0}, nil
	case LevelPatch:
		return Version{v.Major, v.Minor, v.Patch + 1}, nil
	case LevelNone:
	}
	return v, errors.New("no bump level")
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: nextversion latest | nextversion next -latest vX.Y.Z")
	}
	in, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	switch args[0] {
	case "latest":
		v, err := Latest(strings.Fields(string(in)))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, v)
		return err
	case "next":
		if len(args) != 3 || args[1] != "-latest" {
			return errors.New("usage: nextversion next -latest vX.Y.Z")
		}
		cur, ok := ParseTag(args[2])
		if !ok {
			return fmt.Errorf("bad -latest %q", args[2])
		}
		var prs []PR
		if err := json.Unmarshal(in, &prs); err != nil {
			return fmt.Errorf("reading PRs: %w", err)
		}
		if len(prs) == 0 {
			_, err = fmt.Fprintln(stdout, "release=false\nreason=no merged pull request since "+cur.String())
			return err
		}
		level := LevelForAll(prs)
		if level == LevelNone {
			_, err = fmt.Fprintln(stdout, "release=false\nreason=every merged pull request since "+cur.String()+" is labelled no-release")
			return err
		}
		next, err := Bump(cur, level)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "release=true\nlevel=%s\nversion=%s\n", level, next)
		return err
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "nextversion:", err)
		os.Exit(1)
	}
}
