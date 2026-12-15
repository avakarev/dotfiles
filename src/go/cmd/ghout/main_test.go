package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
	"github.com/avakarev/dotfiles/src/go/internal/term"
)

func TestParseArgs(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{nil, "."},
		{[]string{"../repo"}, "../repo"},
		{[]string{"--", "-dir"}, "-dir"},
	} {
		got, err := parseArgs(tt.args, io.Discard)
		if err != nil || got != tt.want {
			t.Errorf("parseArgs(%q) = %q, %v; want %q", tt.args, got, err, tt.want)
		}
	}

	for _, tt := range []struct {
		args []string
		want error
	}{
		{[]string{"-h"}, flag.ErrHelp},
		{[]string{"--help"}, flag.ErrHelp},
		{[]string{"-bogus"}, cli.ErrFlags},
		{[]string{"a", "b"}, errUsage},
	} {
		if _, err := parseArgs(tt.args, io.Discard); !errors.Is(err, tt.want) {
			t.Errorf("parseArgs(%q): err = %v, want %v", tt.args, err, tt.want)
		}
	}
}

func TestCollectUses(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".github", "workflows")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ci.yml", `
jobs:
  test:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - run: make test
      - uses: actions/setup-go@v5
  release:
    uses: octo/shared/.github/workflows/release.yml@v1
  local:
    uses: ./.github/workflows/local.yml
`)
	write("lint.yaml", `
jobs:
  lint:
    steps:
      - uses: actions/checkout@v4
      - uses: golangci/golangci-lint-action@v8
`)
	write("notes.txt", "jobs: {}")

	got, err := collectUses(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"./.github/workflows/local.yml",
		"actions/checkout@v4",
		"actions/setup-go@v5",
		"golangci/golangci-lint-action@v8",
		"octo/shared/.github/workflows/release.yml@v1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("collectUses =\n%q\nwant\n%q", got, want)
	}
}

func TestCollectUsesErrors(t *testing.T) {
	if _, err := collectUses(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing directory: want error")
	}
	if _, err := collectUses(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no workflow files") {
		t.Errorf("empty directory: err = %v, want \"no workflow files\"", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad.yml"), []byte("jobs: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := collectUses(dir); err == nil {
		t.Error("invalid YAML: want error")
	}
}

func TestParseUses(t *testing.T) {
	tests := []struct {
		in              string
		name, repo, ref string
		ok              bool
	}{
		{"actions/checkout@v4", "actions/checkout", "actions/checkout", "v4", true},
		{"github/codeql-action/init@v3", "github/codeql-action/init", "github/codeql-action", "v3", true},
		{"octo/shared/.github/workflows/r.yml@main", "octo/shared/.github/workflows/r.yml", "octo/shared", "main", true},
		{"./.github/actions/local", "", "", "", false},
		{"./local@v1", "", "", "", false},
		{"docker://alpine:3.20@sha256:abc", "", "", "", false},
		{"checkout@v4", "", "", "", false},
		{"actions/checkout", "", "", "", false},
		{"-bad/x@v1", "-bad/x", "-bad/x", "v1", true}, // valid per repoRe, git gets a full URL
		{"a b/c@v1", "", "", "", false},
	}
	for _, tt := range tests {
		name, repo, ref, ok := parseUses(tt.in)
		if name != tt.name || repo != tt.repo || ref != tt.ref || ok != tt.ok {
			t.Errorf("parseUses(%q) = %q, %q, %q, %v; want %q, %q, %q, %v",
				tt.in, name, repo, ref, ok, tt.name, tt.repo, tt.ref, tt.ok)
		}
	}
}

const (
	sha1 = "1111111111111111111111111111111111111111"
	sha2 = "2222222222222222222222222222222222222222"
	sha3 = "3333333333333333333333333333333333333333"
	sha4 = "4444444444444444444444444444444444444444"
	sha5 = "5555555555555555555555555555555555555555"
)

func TestParseLsRemote(t *testing.T) {
	out := strings.Join([]string{
		sha4 + "\trefs/tags/v1.0.0",      // annotated: tag object ...
		sha1 + "\trefs/tags/v1.0.0^{}",   // ... and the commit it points to
		sha1 + "\trefs/tags/v1",          // lightweight
		sha2 + "\trefs/heads/main",       // not a tag
		"garbage",                        // ignored
		sha3 + "\trefs/tags/v2.0.0-rc.1", // last line without newline
	}, "\n")

	got := parseLsRemote(out)
	want := map[string]string{"v1.0.0": sha1, "v1": sha1, "v2.0.0-rc.1": sha3}
	if len(got) != len(want) {
		t.Fatalf("parseLsRemote = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("parseLsRemote[%q] = %q, want %q", k, got[k], v)
		}
	}
}

func TestVersions(t *testing.T) {
	tags := map[string]string{
		"v4":          sha1,
		"v4.2":        sha1,
		"v4.2.2":      sha1,
		"v4.3.0-rc.1": sha1, // higher, but a prerelease: v4.2.2 still wins
		"v4.2.1":      sha2,
		"v5.0.0":      sha3,
		"v6.0.0-rc.1": sha4,
		"nightly":     sha5,
	}

	for _, tt := range []struct{ ref, want string }{
		{"v4", "v4.2.2"}, // floating tag resolves to the most specific one
		{"v4.2.1", "v4.2.1"},
		{sha3, "v5.0.0"}, // pinned SHA
		{strings.ToUpper(sha2), "v4.2.1"},
		{sha4, "v6.0.0-rc.1"}, // only a prerelease on this commit
		{"v4.3.0-rc.1", "v4.2.2"},
		{"6666666666666666666666666666666666666666", "untagged"},
		{"nightly", "nightly"}, // tag, but not semver
		{"main", "main"},       // branch
	} {
		if got := currentVersion(tt.ref, tags); got != tt.want {
			t.Errorf("currentVersion(%q) = %q, want %q", tt.ref, got, tt.want)
		}
	}

	if got := latestVersion(tags); got != "v5.0.0" {
		t.Errorf("latestVersion = %q, want v5.0.0 (prereleases are skipped)", got)
	}
	if got := latestVersion(map[string]string{"nightly": sha1}); got != "-" {
		t.Errorf("latestVersion without semver tags = %q, want -", got)
	}
	if got := latestVersion(map[string]string{"1.2.3": sha1, "1.10.0": sha2}); got != "1.10.0" {
		t.Errorf("latestVersion without v prefix = %q, want 1.10.0", got)
	}
}

func TestNewer(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{"v1.0.0", "", true},
		{"v1.2.0", "v1.10.0", false},
		{"v1.10.0", "v1.2.0", true},
		{"v4.0.0", "v4", true}, // equal version, more specific wins
		{"v4", "v4.0.0", false},
	} {
		if got := newer(tt.a, tt.b); got != tt.want {
			t.Errorf("newer(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestBumpColor(t *testing.T) {
	for _, tt := range []struct{ current, latest, want string }{
		{"v4.2.2", "v4.2.2", ""},
		{"v5.0.0", "v4.2.2", ""},
		{"v4.2.1", "v4.2.2", term.Yellow},
		{"v4.1.0", "v4.2.0", term.Yellow},
		{"v4.2.2", "v5.0.0", term.Red},
		{"main", "v5.0.0", ""},
		{"v4.2.2", "-", ""},
	} {
		if got := bumpColor(tt.current, tt.latest); got != tt.want {
			t.Errorf("bumpColor(%q, %q) = %q, want %q", tt.current, tt.latest, got, tt.want)
		}
	}
}

func TestWriteTable(t *testing.T) {
	rows := [][]string{
		{"ACTION", "CURRENT", "LATEST"},
		{"actions/checkout", "v4.2.2", "v5.0.0"},
		{"a/b", "ü", "v1"},
	}
	var b strings.Builder
	if err := writeTable(&b, rows, []string{"", term.Red, ""}); err != nil {
		t.Fatal(err)
	}
	want := "ACTION            CURRENT  LATEST\n" +
		"actions/checkout  " + term.Red + "v4.2.2" + term.Reset + "   v5.0.0\n" +
		"a/b               ü        v1\n"
	if b.String() != want {
		t.Errorf("writeTable =\n%q\nwant\n%q", b.String(), want)
	}
}

// TestPrintVersionsColor checks that with color the CURRENT cell is red for
// a major update and yellow for a minor one, and that without color the
// table has no escape codes.
func TestPrintVersionsColor(t *testing.T) {
	old := lookupTags
	defer func() { lookupTags = old }()
	tags := map[string]map[string]string{
		"o/major": {"v1.0.0": sha1, "v2.0.0": sha2},
		"o/minor": {"v1.0.0": sha1, "v1.1.0": sha2},
		"o/same":  {"v1.0.0": sha1},
	}
	lookupTags = func(repo string) (map[string]string, error) { return tags[repo], nil }
	uses := []string{"o/major@v1.0.0", "o/minor@v1.0.0", "o/same@v1.0.0"}

	var out strings.Builder
	if err := printVersions(&out, io.Discard, uses, true); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ action, color string }{
		{"o/major", term.Red},
		{"o/minor", term.Yellow},
	} {
		want := tt.action + "  " + tt.color + "v1.0.0" + term.Reset
		if !strings.Contains(out.String(), want) {
			t.Errorf("table is missing %q:\n%q", want, out.String())
		}
	}
	for line := range strings.Lines(out.String()) {
		if strings.HasPrefix(line, "o/same ") && strings.Contains(line, "\x1b[") {
			t.Errorf("an up-to-date version is colored: %q", line)
		}
	}
	if n := strings.Count(out.String(), "\x1b["); n != 4 { // a color and a reset for each update
		t.Errorf("table has %d escape codes, want 4:\n%q", n, out.String())
	}

	out.Reset()
	if err := printVersions(&out, io.Discard, uses, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "\x1b[") {
		t.Errorf("table has escape codes with color disabled:\n%q", out.String())
	}
}

// TestPrintVersionsErrors checks that a failed lookup is reported once per
// repo, in repo order, however many of its actions are used, and that the
// table still has a row for each of them.
func TestPrintVersionsErrors(t *testing.T) {
	old := lookupTags
	defer func() { lookupTags = old }()
	lookupTags = func(repo string) (map[string]string, error) {
		if repo == "o/ok" {
			return map[string]string{"v1.0.0": sha1}, nil
		}
		return nil, errors.New("not found")
	}
	uses := []string{"o/b@v1", "o/ok@v1.0.0", "o/a/init@v1", "o/a/analyze@v1", "o/a/init@v2"}

	var out, errOut strings.Builder
	if err := printVersions(&out, &errOut, uses, false); !errors.Is(err, errLookup) {
		t.Errorf("printVersions: err = %v, want errLookup", err)
	}
	if want := "ghout: o/a: not found\nghout: o/b: not found\n"; errOut.String() != want {
		t.Errorf("stderr = %q, want %q", errOut.String(), want)
	}
	if rows := strings.Count(out.String(), "\n"); rows != 1+len(uses) {
		t.Errorf("table has %d lines, want %d:\n%s", rows, 1+len(uses), out.String())
	}
	if got := strings.Count(out.String(), "?"); got != 2*4 { // LATEST and LATEST SHA of 4 rows
		t.Errorf("table has %d \"?\" cells, want 8:\n%s", got, out.String())
	}
}

// TestPrintVersionsLimit checks that tags are looked up once per repo, and
// no more than maxLsRemote at a time.
func TestPrintVersionsLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			mu          sync.Mutex
			active, top int
			calls       = make(map[string]int)
		)
		release := make(chan struct{})
		old := lookupTags
		defer func() { lookupTags = old }()
		lookupTags = func(repo string) (map[string]string, error) {
			mu.Lock()
			calls[repo]++
			active++
			top = max(top, active)
			mu.Unlock()
			<-release
			mu.Lock()
			active--
			mu.Unlock()
			return map[string]string{"v1.0.0": sha1}, nil
		}

		const repos = 3 * maxLsRemote
		var uses []string
		for i := range repos {
			// Two actions in each repo, which share one lookup.
			uses = append(uses, fmt.Sprintf("o/r%d/a@v1.0.0", i), fmt.Sprintf("o/r%d/b@v1.0.0", i))
		}
		var out, errOut strings.Builder
		done := make(chan error, 1)
		go func() { done <- printVersions(&out, &errOut, uses, false) }()

		synctest.Wait() // every lookup that can start has started
		mu.Lock()
		if active != maxLsRemote {
			t.Errorf("%d lookups running at once, want %d", active, maxLsRemote)
		}
		mu.Unlock()
		close(release)

		if err := <-done; err != nil {
			t.Fatalf("printVersions: %v\n%s", err, errOut.String())
		}
		if top != maxLsRemote {
			t.Errorf("up to %d lookups ran at once, want %d", top, maxLsRemote)
		}
		if len(calls) != repos {
			t.Errorf("looked up %d repos, want %d", len(calls), repos)
		}
		for repo, n := range calls {
			if n != 1 {
				t.Errorf("%s looked up %d times, want once", repo, n)
			}
		}
		if rows := strings.Count(out.String(), "\n"); rows != 1+len(uses) {
			t.Errorf("table has %d lines, want %d:\n%s", rows, 1+len(uses), out.String())
		}
	})
}
