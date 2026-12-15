// Command pkghat adds or removes the caret ("^") range prefix on versions in
// the dependencies and devDependencies sections of ./package.json. It is a
// small helper for manually re-shaking the dependency tree in Node projects.
//
// Usage:
//
//	pkghat off
//	pkghat on
//
// "on" adds a "^" to exact semver versions (e.g. 1.2.3 becomes ^1.2.3) and
// "off" undoes that (^1.2.3 becomes 1.2.3). Other ranges, tags, URLs and
// protocols are left untouched. Only the versions that change are rewritten:
// everything else in the file (key order, indentation, line endings, the
// final newline, escapes) stays byte for byte as it was. The file is only
// written (atomically) when something changed.
package main

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
)

const fileName = "package.json"

// depSections lists the package.json sections whose versions are rewritten.
var depSections = map[string]bool{
	"dependencies":    true,
	"devDependencies": true,
}

// exactSemver matches a plain pinned version (e.g. 1.2.3, 1.2.3-beta.1+build.5).
// Only these get a hat; ranges, tags, URLs and protocols are left untouched.
var exactSemver = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)

var errUsage = cli.Usage("pkghat off|on")

func main() { cli.Exit("pkghat", run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, w, stderr io.Writer) error {
	cmd, err := parseArgs(args, stderr)
	if err != nil {
		return err
	}

	transform, verb := addHat, "added"
	if cmd == "off" {
		transform, verb = removeHat, "removed"
	}

	data, err := os.ReadFile(fileName)
	if err != nil {
		return fmt.Errorf("reading %s: %w", fileName, err)
	}

	out, changed, err := rewrite(data, transform)
	if err != nil {
		return fmt.Errorf("parsing %s: %w", fileName, err)
	}
	if changed == 0 {
		_, err := fmt.Fprintf(w, "no hats %s, %s is unchanged\n", verb, fileName)
		return err
	}

	if err := writeFileAtomic(fileName, out); err != nil {
		return fmt.Errorf("saving %s: %w", fileName, err)
	}

	_, err = fmt.Fprintf(w, "%d hat(s) %s\n", changed, verb)
	return err
}

// parseArgs returns the command from the command line, "on" or "off". Flag
// errors and -h are reported to stderr by the flag package.
func parseArgs(args []string, stderr io.Writer) (string, error) {
	flags := cli.FlagSet("pkghat", stderr, errUsage)
	if err := cli.Parse(flags, args); err != nil {
		return "", err
	}
	if flags.NArg() != 1 {
		return "", errUsage
	}
	switch cmd := flags.Arg(0); cmd {
	case "on", "off":
		return cmd, nil
	default:
		return "", fmt.Errorf("unknown command %q\n%w", cmd, errUsage)
	}
}

// edit replaces the bytes [start, end) of the file with text.
type edit struct {
	start, end int64
	text       []byte
}

// rewrite applies fn to every string version in the dependency sections of
// the package.json in data, and returns data with the versions that changed
// replaced, and how many there were. All of data is checked to be one JSON
// object, so a broken file is reported rather than half rewritten.
// Duplicate names are allowed, as in JavaScript's JSON.parse.
func rewrite(data []byte, fn func(string) string) ([]byte, int, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(data), jsontext.AllowDuplicateNames(true))
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, 0, err
	}
	if tok.Kind() != '{' {
		return nil, 0, errors.New("top-level JSON must be an object")
	}

	var edits []edit
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return nil, 0, err
		}
		if depSections[name.String()] && dec.PeekKind() == '{' {
			if edits, err = sectionEdits(dec, fn, edits); err != nil {
				return nil, 0, err
			}
		} else if err := dec.SkipValue(); err != nil {
			return nil, 0, err
		}
	}
	if _, err := dec.ReadToken(); err != nil { // the closing '}'
		return nil, 0, err
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		if err == nil {
			err = fmt.Errorf("unexpected data after the top-level object at offset %d", dec.InputOffset())
		}
		return nil, 0, err
	}

	var b bytes.Buffer
	last := int64(0)
	for _, e := range edits {
		b.Write(data[last:e.start])
		b.Write(e.text)
		last = e.end
	}
	b.Write(data[last:])
	return b.Bytes(), len(edits), nil
}

// sectionEdits reads the dependency section object dec is at, and appends
// an edit to edits for each string version that fn changes.
func sectionEdits(dec *jsontext.Decoder, fn func(string) string, edits []edit) ([]edit, error) {
	if _, err := dec.ReadToken(); err != nil { // the opening '{'
		return nil, err
	}
	for dec.PeekKind() != '}' {
		if _, err := dec.ReadToken(); err != nil { // the package name
			return nil, err
		}
		if dec.PeekKind() != '"' {
			if err := dec.SkipValue(); err != nil {
				return nil, err
			}
			continue
		}

		// raw is the string exactly as written, quotes and escapes
		// included, and ends where the decoder is now.
		raw, err := dec.ReadValue()
		if err != nil {
			return nil, err
		}
		end := dec.InputOffset()
		version, err := jsontext.AppendUnquote(nil, raw)
		if err != nil {
			return nil, err
		}
		if v := fn(string(version)); v != string(version) {
			text, err := jsontext.AppendQuote(nil, v)
			if err != nil {
				return nil, err
			}
			edits = append(edits, edit{start: end - int64(len(raw)), end: end, text: text})
		}
	}
	_, err := dec.ReadToken() // the closing '}'
	return edits, err
}

// writeFileAtomic replaces path with data, keeping its permissions. It writes
// to a temporary file in the same directory and renames it over path, so an
// interrupted run never leaves a truncated file behind. If path is a
// symlink, the file it points to is replaced and the link is kept.
func writeFileAtomic(path string, data []byte) (err error) {
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()

	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	// Flush the data to disk before the rename makes it visible; otherwise
	// a crash right after could leave an empty file in place of the old one.
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

// syncDir flushes dir to disk, so a rename in it survives a crash.
func syncDir(dir string) error {
	d, err := os.Open(dir) // #nosec G304 -- the directory of the file being saved
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

// removeHat is the inverse of addHat: it turns "^1.2.3" into "1.2.3" and
// leaves every other range alone ("^1.2" is not a pin, so it is kept).
func removeHat(version string) string {
	if v, ok := strings.CutPrefix(version, "^"); ok && exactSemver.MatchString(v) {
		return v
	}
	return version
}

func addHat(version string) string {
	if exactSemver.MatchString(version) {
		return "^" + version
	}
	return version
}
