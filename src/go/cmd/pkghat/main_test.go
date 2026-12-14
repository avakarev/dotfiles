package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHats(t *testing.T) {
	for _, tt := range []struct{ in, on, off string }{
		{"1.2.3", "^1.2.3", "1.2.3"},
		{"^1.2.3", "^1.2.3", "1.2.3"},
		{"1.2.3-beta.1+build.5", "^1.2.3-beta.1+build.5", "1.2.3-beta.1+build.5"},
		{"^1.2", "^1.2", "^1.2"}, // not a pin, so off keeps it
		{"~1.2.3", "~1.2.3", "~1.2.3"},
		{">=1.0.0 <2", ">=1.0.0 <2", ">=1.0.0 <2"},
		{"latest", "latest", "latest"},
		{"workspace:^1.2.3", "workspace:^1.2.3", "workspace:^1.2.3"},
		{"github:user/repo#v1.2.3", "github:user/repo#v1.2.3", "github:user/repo#v1.2.3"},
	} {
		if got := addHat(tt.in); got != tt.on {
			t.Errorf("addHat(%q) = %q, want %q", tt.in, got, tt.on)
		}
		if got := removeHat(tt.in); got != tt.off {
			t.Errorf("removeHat(%q) = %q, want %q", tt.in, got, tt.off)
		}
	}
}

func TestDetectIndent(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"{\n  \"a\": 1\n}\n", "  "},
		{"{\n    \"a\": 1\n}\n", "    "},
		{"{\n\t\"a\": 1\n}\n", "\t"},
		{"{\n\n   \n  \"a\": 1\n}\n", "  "}, // blank lines are skipped
		{`{"a": 1}`, "  "},
	} {
		if got := detectIndent([]byte(tt.in)); got != tt.want {
			t.Errorf("detectIndent(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

const input = `{
    "name": "demo",
    "scripts": {"test": "a && b < c"},
    "dependencies": {
        "zeta": "1.0.0",
        "alpha": "^2.1.0",
        "beta": "~3.0.0"
    },
    "devDependencies": {
        "gamma": "4.5.6"
    },
    "peerDependencies": {
        "delta": "1.0.0"
    },
    "files": ["dist", 1, 2.50, true, null]
}
`

func TestRun(t *testing.T) {
	t.Chdir(t.TempDir())
	// 0640 differs from the 0600 os.CreateTemp uses, so the check below
	// proves the permissions are carried over.
	if err := os.WriteFile(fileName, []byte(input), 0o640); err != nil { // #nosec G306 -- see above
		t.Fatal(err)
	}

	var out strings.Builder
	if err := run([]string{"on"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "2 hat(s) added\n" {
		t.Errorf("on: output = %q", got)
	}

	data := readFile(t, fileName)
	for _, want := range []string{
		`"zeta": "^1.0.0"`,
		`"alpha": "^2.1.0"`,
		`"beta": "~3.0.0"`,
		`"gamma": "^4.5.6"`,
		`"delta": "1.0.0"`, // peerDependencies are left alone
		`"a && b < c"`,     // no HTML escaping
		"\n    \"name\"",   // 4-space indent kept
		`2.50`,             // numbers kept as written
	} {
		if !strings.Contains(data, want) {
			t.Errorf("on: output file is missing %q:\n%s", want, data)
		}
	}
	if strings.Index(data, `"zeta"`) > strings.Index(data, `"alpha"`) {
		t.Errorf("on: key order not preserved:\n%s", data)
	}

	info, err := os.Stat(fileName)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o640 {
		t.Errorf("on: permissions = %o, want 640", perm)
	}

	// A second "on" has nothing to do and must not touch the file.
	out.Reset()
	if err := run([]string{"on"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "no hats added") {
		t.Errorf("second on: output = %q", out.String())
	}

	out.Reset()
	if err := run([]string{"off"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "3 hat(s) removed\n" {
		t.Errorf("off: output = %q", got)
	}
	data = readFile(t, fileName)
	for _, want := range []string{`"zeta": "1.0.0"`, `"alpha": "2.1.0"`, `"gamma": "4.5.6"`} {
		if !strings.Contains(data, want) {
			t.Errorf("off: output file is missing %q:\n%s", want, data)
		}
	}

	// No temporary files are left behind.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("directory has %d entries, want only %s", len(entries), fileName)
	}
}

func TestRunSymlink(t *testing.T) {
	t.Chdir(t.TempDir())
	target := filepath.Join("shared", fileName)
	if err := os.Mkdir("shared", 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, fileName); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{"on"}, &strings.Builder{}); err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(fileName)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("%s was replaced by a regular file, want the symlink kept", fileName)
	}
	if data := readFile(t, target); !strings.Contains(data, `"zeta": "^1.0.0"`) {
		t.Errorf("symlink target wasn't updated:\n%s", data)
	}

	// The temporary file is created next to the target, and removed.
	for dir, want := range map[string]int{".": 2, "shared": 1} { // . has the link and shared/
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != want {
			t.Errorf("%s has %d entries, want %d", dir, len(entries), want)
		}
	}
}

func TestRunErrors(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, args := range [][]string{nil, {"on", "off"}, {"maybe"}} {
		if err := run(args, &strings.Builder{}); !errors.Is(err, errUsage) {
			t.Errorf("run(%q): err = %v, want usage error", args, err)
		}
	}

	if err := run([]string{"on"}, &strings.Builder{}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing package.json: err = %v", err)
	}

	for _, content := range []string{"[1, 2]", `{"a": `, `{"a": 1} {}`} {
		if err := os.WriteFile(fileName, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"on"}, &strings.Builder{}); err == nil {
			t.Errorf("package.json %q: want error", content)
		}
		if got := readFile(t, fileName); got != content {
			t.Errorf("package.json %q was modified to %q", content, got)
		}
	}
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
