// Command pkghat adds or removes the caret ("^") range prefix on versions in
// the dependencies and devDependencies sections of ./package.json. It is a
// small helper for manually re-shaking the dependency tree in Node projects.
//
// Usage:
//
//	pkghat off
//	pkghat on
//
// "off" strips a leading "^" from every version. "on" adds one only to exact
// semver versions (e.g. 1.2.3); other ranges, tags, URLs and protocols are
// left untouched. Key order is preserved and the file is rewritten with
// 2-space indentation.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if errors.Is(err, errUsage) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) != 1 {
		return errUsage
	}

	var (
		transform func(string) string
		message   string
	)
	switch args[0] {
	case "off":
		transform, message = removeHat, "hats removed"
	case "on":
		transform, message = addHat, "hats added"
	default:
		return fmt.Errorf("unknown command %q\n%w", args[0], errUsage)
	}

	info, err := os.Stat(fileName)
	if err != nil {
		return fmt.Errorf("reading %s: %w", fileName, err)
	}

	data, err := os.ReadFile(fileName)
	if err != nil {
		return fmt.Errorf("reading %s: %w", fileName, err)
	}

	var pkg OrderedObject
	if err := json.Unmarshal(data, &pkg); err != nil {
		return fmt.Errorf("parsing %s: %w", fileName, err)
	}

	updateDeps(pkg, transform)

	raw, err := pkg.MarshalJSON()
	if err != nil {
		return fmt.Errorf("marshaling JSON: %w", err)
	}

	var out bytes.Buffer
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		return fmt.Errorf("formatting JSON: %w", err)
	}
	out.WriteByte('\n')

	// Reuse the original file's permissions, since this is an in-place update.
	if err := os.WriteFile(fileName, out.Bytes(), info.Mode().Perm()); err != nil {
		return fmt.Errorf("saving %s: %w", fileName, err)
	}

	fmt.Println(message)
	return nil
}

// updateDeps applies fn to every string version in the dependency sections.
// Elements are modified in place; the slices share their backing arrays with pkg.
func updateDeps(pkg OrderedObject, fn func(string) string) {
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
				deps[j].Value = fn(version)
			}
		}
	}
}

func removeHat(version string) string {
	return strings.TrimPrefix(version, "^")
}

func addHat(version string) string {
	if exactSemver.MatchString(version) {
		return "^" + version
	}
	return version
}
