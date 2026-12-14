// Command ghout lists all actions (`jobs.<id>.steps[].uses`) and reusable
// workflows (`jobs.<id>.uses`) referenced in GitHub workflow files, together
// with their current and latest versions.
//
// Usage:
//
//	ghout [repo-dir]
//
// repo-dir defaults to the current directory. Tags are fetched with
// `git ls-remote`, so no GitHub token is required.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
	"golang.org/x/mod/semver"

	"github.com/avakarev/dotfiles/src/go/internal/term"
)

// workflow models only the parts of a workflow file we care about.
type workflow struct {
	Jobs map[string]struct {
		Uses  string `yaml:"uses"` // reusable workflow
		Steps []struct {
			Uses string `yaml:"uses"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

var (
	repoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	shaRe  = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

const lsRemoteTimeout = 30 * time.Second

var (
	errUsage = errors.New("usage: ghout [repo-dir]")
	// errFlags means the flag package already reported the problem.
	errFlags = errors.New("invalid flags")
)

func main() {
	root, err := parseArgs(os.Args[1:], os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return
	case errors.Is(err, errFlags):
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	uses, err := collectUses(filepath.Join(root, ".github", "workflows"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "ghout:", err)
		os.Exit(1)
	}

	if !printVersions(uses) {
		os.Exit(1)
	}
}

// parseArgs returns the repo dir from the command line ("." by default).
// Flag errors and -h are reported to stderr by the flag package; a dir
// starting with "-" can be passed after "--".
func parseArgs(args []string, stderr io.Writer) (string, error) {
	flags := flag.NewFlagSet("ghout", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), errUsage)
	}

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return "", err
		}
		return "", fmt.Errorf("%w: %w", errFlags, err)
	}

	switch flags.NArg() {
	case 0:
		return ".", nil
	case 1:
		return flags.Arg(0), nil
	default:
		return "", errUsage
	}
}

// collectUses parses every workflow file in dir and returns unique `uses`
// values sorted a-z.
func collectUses(dir string) ([]string, error) {
	var files []string
	for _, pattern := range []string{"*.yml", "*.yaml"} {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			return nil, err
		}
		files = append(files, matches...)
	}
	if len(files) == 0 {
		// Glob doesn't report a missing directory, so say what's wrong.
		if _, err := os.Stat(dir); err != nil { // #nosec G703 -- the user-selected repo dir is the point
			return nil, err
		}
		return nil, fmt.Errorf("no workflow files (*.yml, *.yaml) in %s", dir)
	}

	seen := make(map[string]struct{})
	for _, file := range files {
		data, err := os.ReadFile(file) // #nosec G304 G703 -- reading user-selected workflow files is the point
		if err != nil {
			return nil, err
		}

		var wf workflow
		if err := yaml.Unmarshal(data, &wf); err != nil {
			return nil, fmt.Errorf("parse %s: %w", file, err)
		}

		for _, job := range wf.Jobs {
			if job.Uses != "" {
				seen[job.Uses] = struct{}{}
			}
			for _, step := range job.Steps {
				if step.Uses != "" {
					seen[step.Uses] = struct{}{}
				}
			}
		}
	}

	return slices.Sorted(maps.Keys(seen)), nil
}

// printVersions resolves current/latest versions for each `uses` value and
// prints them as a table. It returns false if any lookup failed.
func printVersions(uses []string) bool {
	// Fetch tags once per repo, concurrently. Several actions may live in one
	// repo (e.g. github/codeql-action/init and github/codeql-action/analyze).
	type result struct {
		tags map[string]string
		err  error
	}
	results := make(map[string]*result)
	for _, u := range uses {
		if _, repo, _, ok := parseUses(u); ok {
			results[repo] = &result{}
		}
	}

	var wg sync.WaitGroup
	for repo, res := range results {
		wg.Go(func() {
			res.tags, res.err = listTags(repo)
		})
	}
	wg.Wait()

	ok := true
	color := term.ColorEnabled(os.Stdout)
	rows := [][]string{{"ACTION", "CURRENT", "LATEST", "LATEST SHA"}}
	colors := []string{""} // per-row color of the CURRENT cell
	for _, u := range uses {
		name, repo, ref, valid := parseUses(u)
		if !valid {
			continue // local (./...) or docker:// actions have no upstream tags
		}

		res := results[repo]
		if res.err != nil {
			fmt.Fprintf(os.Stderr, "ghout: %s: %v\n", repo, res.err)
			rows = append(rows, []string{name, ref, "?", "?"})
			colors = append(colors, "")
			ok = false
			continue
		}

		// Tags map to peeled commit SHAs, so this is directly usable as a pin.
		current, latest, latestSHA := currentVersion(ref, res.tags), latestVersion(res.tags), "-"
		if sha, found := res.tags[latest]; found {
			latestSHA = sha
		}

		rows = append(rows, []string{name, current, latest, latestSHA})
		if color {
			colors = append(colors, bumpColor(current, latest))
		} else {
			colors = append(colors, "")
		}
	}

	if err := writeTable(os.Stdout, rows, colors); err != nil {
		fmt.Fprintln(os.Stderr, "ghout:", err)
		return false
	}

	return ok
}

const (
	currentCol = 1 // index of the CURRENT column
	colGap     = 2 // spaces between columns
)

// writeTable writes rows as space-aligned columns, wrapping the CURRENT cell
// of row i in colors[i] (if non-empty). Padding is computed from the plain
// text so ANSI escapes don't break alignment.
func writeTable(w io.Writer, rows [][]string, colors []string) error {
	var widths []int
	for _, row := range rows {
		for i, cell := range row {
			if i >= len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(cell))
		}
	}

	var b strings.Builder
	for r, row := range rows {
		for i, cell := range row {
			if i == currentCol {
				b.WriteString(term.Colorize(colors[r], cell))
			} else {
				b.WriteString(cell)
			}
			if i < len(row)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(cell)+colGap))
			}
		}
		b.WriteByte('\n')
	}

	_, err := io.WriteString(w, b.String())
	return err
}

// bumpColor returns red for a major update, yellow for minor/patch, and ""
// when current is up to date or either version isn't semver.
func bumpColor(current, latest string) string {
	cur, lat := normalize(current), normalize(latest)
	if !semver.IsValid(cur) || !semver.IsValid(lat) || semver.Compare(cur, lat) >= 0 {
		return ""
	}
	if semver.Major(cur) != semver.Major(lat) {
		return term.Red
	}
	return term.Yellow
}

// parseUses splits `owner/repo[/path]@ref` into the action name (everything
// before "@"), "owner/repo" and ref.
func parseUses(u string) (name, repo, ref string, ok bool) {
	at := strings.LastIndex(u, "@")
	if at < 0 || strings.HasPrefix(u, "./") || strings.HasPrefix(u, "docker://") {
		return "", "", "", false
	}

	name = u[:at]
	parts := strings.SplitN(name, "/", 3)
	if len(parts) < 2 {
		return "", "", "", false
	}

	repo = parts[0] + "/" + parts[1]
	if !repoRe.MatchString(repo) {
		return "", "", "", false
	}

	return name, repo, u[at+1:], true
}

// listTags returns a map of tag name -> commit SHA for a GitHub repo.
func listTags(repo string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), lsRemoteTimeout)
	defer cancel()

	// repo is validated by repoRe, so it can't inject flags or other URLs.
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--tags", "https://github.com/"+repo+".git") // #nosec G204
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-remote: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	return parseLsRemote(string(out)), nil
}

// parseLsRemote parses `git ls-remote --tags` output into a map of tag name
// -> commit SHA.
func parseLsRemote(out string) map[string]string {
	tags := make(map[string]string)
	for line := range strings.Lines(out) {
		sha, ref, found := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if !found {
			continue
		}
		name, isTag := strings.CutPrefix(ref, "refs/tags/")
		if !isTag {
			continue
		}

		// Annotated tags appear twice: "v1" -> tag object and "v1^{}" -> commit.
		// The peeled (^{}) entry is the commit we want.
		if base, peeled := strings.CutSuffix(name, "^{}"); peeled {
			tags[base] = sha
		} else if _, exists := tags[name]; !exists {
			tags[name] = sha
		}
	}

	return tags
}

// currentVersion returns the most specific semver tag pointing at the same
// commit as ref. A floating tag like "v4" resolves to e.g. "v4.2.2". Stable
// releases win over prereleases on the same commit (v4.2.2 over a higher
// v4.3.0-rc.1); a prerelease is only shown when nothing else is tagged there.
func currentVersion(ref string, tags map[string]string) string {
	commit, isTag := tags[ref]
	switch {
	case isTag:
	case shaRe.MatchString(ref):
		commit = ref
	default:
		return ref // branch or unknown ref
	}

	best, bestStable := "", ""
	for tag, sha := range tags {
		v := normalize(tag)
		if !strings.EqualFold(sha, commit) || !semver.IsValid(v) {
			continue
		}
		if newer(tag, best) {
			best = tag
		}
		if semver.Prerelease(v) == "" && newer(tag, bestStable) {
			bestStable = tag
		}
	}

	switch {
	case bestStable != "":
		return bestStable
	case best != "":
		return best
	case isTag:
		return ref
	default:
		return "untagged"
	}
}

// latestVersion returns the highest stable (non-prerelease) semver tag.
func latestVersion(tags map[string]string) string {
	best := ""
	for tag := range tags {
		v := normalize(tag)
		if semver.IsValid(v) && semver.Prerelease(v) == "" && newer(tag, best) {
			best = tag
		}
	}
	if best == "" {
		return "-"
	}
	return best
}

// newer reports whether tag a should be preferred over tag b. On equal
// versions (v4 vs v4.0.0) the more specific, longer tag wins.
func newer(a, b string) bool {
	if b == "" {
		return true
	}
	if c := semver.Compare(normalize(a), normalize(b)); c != 0 {
		return c > 0
	}
	return len(a) > len(b)
}

// normalize adds the "v" prefix required by x/mod/semver (e.g. "1.2.3").
func normalize(tag string) string {
	if strings.HasPrefix(tag, "v") {
		return tag
	}
	return "v" + tag
}
