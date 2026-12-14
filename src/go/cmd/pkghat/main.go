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
// protocols are left untouched. Key order and the file's indentation are
// preserved, and the file is only rewritten (atomically) when something
// changed.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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

var errUsage = errors.New("usage: pkghat [off | on]")

// OrderedObject is a JSON object that preserves key order.
type OrderedObject []KV

type KV struct {
	Key   string
	Value any
}

func (o *OrderedObject) UnmarshalJSON(data []byte) error {
	// json.Unmarshal validates the whole input before calling this,
	// so no trailing-content check is needed here.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	v, err := decodeAny(dec)
	if err != nil {
		return err
	}

	obj, ok := v.(OrderedObject)
	if !ok {
		return errors.New("top-level JSON must be an object")
	}

	*o = obj
	return nil
}

// MarshalJSON emits compact JSON without HTML escaping.
// Call it directly rather than via json.Marshal, which would re-escape &, <, >.
func (o OrderedObject) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')

	for i, kv := range o {
		if i > 0 {
			b.WriteByte(',')
		}

		keyJSON, err := marshalNoEscape(kv.Key)
		if err != nil {
			return nil, err
		}
		b.Write(keyJSON)
		b.WriteByte(':')

		valueJSON, err := marshalAny(kv.Value)
		if err != nil {
			return nil, err
		}
		b.Write(valueJSON)
	}

	b.WriteByte('}')
	return b.Bytes(), nil
}

func decodeAny(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}

	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := OrderedObject{}
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("invalid object key at offset %d", dec.InputOffset())
				}

				value, err := decodeAny(dec)
				if err != nil {
					return nil, err
				}

				obj = append(obj, KV{Key: key, Value: value})
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return obj, nil
		case '[':
			arr := []any{}
			for dec.More() {
				item, err := decodeAny(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, item)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		default:
			return nil, fmt.Errorf("unexpected delimiter %q at offset %d", t, dec.InputOffset())
		}
	case string, bool, nil, json.Number:
		return t, nil
	default:
		return nil, fmt.Errorf("unexpected token type %T at offset %d", tok, dec.InputOffset())
	}
}

func marshalAny(v any) ([]byte, error) {
	switch t := v.(type) {
	case OrderedObject:
		return t.MarshalJSON()
	case []any:
		var b bytes.Buffer
		b.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			itemJSON, err := marshalAny(item)
			if err != nil {
				return nil, err
			}
			b.Write(itemJSON)
		}
		b.WriteByte(']')
		return b.Bytes(), nil
	default:
		return marshalNoEscape(v)
	}
}

// marshalNoEscape is json.Marshal without escaping &, <, > as \u0026 etc.
func marshalNoEscape(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, errUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(args []string, w io.Writer) error {
	if len(args) != 1 {
		return errUsage
	}

	var (
		transform func(string) string
		verb      string
	)
	switch args[0] {
	case "off":
		transform, verb = removeHat, "removed"
	case "on":
		transform, verb = addHat, "added"
	default:
		return fmt.Errorf("unknown command %q\n%w", args[0], errUsage)
	}

	data, err := os.ReadFile(fileName)
	if err != nil {
		return fmt.Errorf("reading %s: %w", fileName, err)
	}

	var pkg OrderedObject
	if err := json.Unmarshal(data, &pkg); err != nil {
		return fmt.Errorf("parsing %s: %w", fileName, err)
	}

	changed := updateDeps(pkg, transform)
	if changed == 0 {
		_, err := fmt.Fprintf(w, "no hats %s, %s is unchanged\n", verb, fileName)
		return err
	}

	raw, err := pkg.MarshalJSON()
	if err != nil {
		return fmt.Errorf("marshaling JSON: %w", err)
	}

	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", detectIndent(data)); err != nil {
		return fmt.Errorf("formatting JSON: %w", err)
	}
	out.WriteByte('\n')

	if err := writeFileAtomic(fileName, out.Bytes()); err != nil {
		return fmt.Errorf("saving %s: %w", fileName, err)
	}

	_, err = fmt.Fprintf(w, "%d hat(s) %s\n", changed, verb)
	return err
}

// detectIndent returns the indentation of the first indented line in data,
// or two spaces if there is none (e.g. a single-line file).
func detectIndent(data []byte) string {
	for line := range bytes.Lines(data) {
		trimmed := bytes.TrimLeft(line, " \t")
		if n := len(line) - len(trimmed); n > 0 && len(bytes.TrimSpace(trimmed)) > 0 {
			return string(line[:n])
		}
	}
	return "  "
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

	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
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
	return os.Rename(tmp.Name(), path)
}

// updateDeps applies fn to every string version in the dependency sections
// and returns how many versions changed. Elements are modified in place; the
// slices share their backing arrays with pkg.
func updateDeps(pkg OrderedObject, fn func(string) string) int {
	changed := 0
	for i := range pkg {
		if !depSections[pkg[i].Key] {
			continue
		}
		deps, ok := pkg[i].Value.(OrderedObject)
		if !ok {
			continue
		}
		for j := range deps {
			if version, ok := deps[j].Value.(string); ok {
				if v := fn(version); v != version {
					deps[j].Value = v
					changed++
				}
			}
		}
	}
	return changed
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
