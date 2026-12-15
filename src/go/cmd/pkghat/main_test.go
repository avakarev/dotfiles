package main

import (
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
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

func TestRewrite(t *testing.T) {
	// CRLF line endings, tabs, no final newline, and escapes that a
	// decode and re-encode would normalize.
	const crlf = "{\r\n" +
		"\t\"name\": \"caf\\u00e9 \\/ <b>&\",\r\n" +
		"\t\"dependencies\": {\"a\": \"1.0.0\", \"b\": \"\\u0031.2.3\", \"c\": \"~1.0.0\", \"d\": 5},\r\n" +
		"\t\"devDependencies\": {}\r\n" +
		"}"
	for _, tt := range []struct {
		name, in, want string
		fn             func(string) string
		changed        int
	}{
		{
			name: "only the changed versions are rewritten",
			in:   crlf, fn: addHat, changed: 2,
			want: strings.NewReplacer(`"a": "1.0.0"`, `"a": "^1.0.0"`, `"b": "\u0031.2.3"`, `"b": "^1.2.3"`).Replace(crlf),
		},
		{
			name: "nothing to change",
			in:   crlf, fn: removeHat, changed: 0, want: crlf,
		},
		{
			name: "duplicate names, as JSON.parse allows",
			in:   `{"dependencies": {"a": "1.0.0", "a": "2.0.0"}}`, fn: addHat, changed: 2,
			want: `{"dependencies": {"a": "^1.0.0", "a": "^2.0.0"}}`,
		},
		{
			name: "sections that aren't objects are left alone",
			in:   `{"dependencies": ["1.0.0"], "devDependencies": "1.0.0"}`, fn: addHat, changed: 0,
			want: `{"dependencies": ["1.0.0"], "devDependencies": "1.0.0"}`,
		},
		{
			name: "nested sections aren't dependency sections",
			in:   `{"x": {"dependencies": {"a": "1.0.0"}}, "dependencies": {"a": "1.0.0"}}` + "\n", fn: addHat, changed: 1,
			want: `{"x": {"dependencies": {"a": "1.0.0"}}, "dependencies": {"a": "^1.0.0"}}` + "\n",
		},
	} {
		out, changed, err := rewrite([]byte(tt.in), tt.fn)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if changed != tt.changed || string(out) != tt.want {
			t.Errorf("%s: rewrite = %d, %q; want %d, %q", tt.name, changed, out, tt.changed, tt.want)
		}
	}

	for _, in := range []string{"", "[1, 2]", `{"a": `, `{"a": 1} {}`, `{"a": 1} x`, `{"dependencies": {"a": }}`} {
		if _, _, err := rewrite([]byte(in), addHat); err == nil {
			t.Errorf("rewrite(%q): want error", in)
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
	if err := run([]string{"on"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "2 hat(s) added\n" {
		t.Errorf("on: output = %q", got)
	}

	// Only the changed versions differ; peerDependencies are left alone.
	wantOn := strings.NewReplacer(`"zeta": "1.0.0"`, `"zeta": "^1.0.0"`, `"gamma": "4.5.6"`, `"gamma": "^4.5.6"`).Replace(input)
	if data := readFile(t, fileName); data != wantOn {
		t.Errorf("on: file =\n%s\nwant\n%s", data, wantOn)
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
	if err := run([]string{"on"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "no hats added") {
		t.Errorf("second on: output = %q", out.String())
	}

	out.Reset()
	if err := run([]string{"off"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "3 hat(s) removed\n" {
		t.Errorf("off: output = %q", got)
	}
	wantOff := strings.Replace(input, `"alpha": "^2.1.0"`, `"alpha": "2.1.0"`, 1)
	if data := readFile(t, fileName); data != wantOff {
		t.Errorf("off: file =\n%s\nwant\n%s", data, wantOff)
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

	if err := run([]string{"on"}, &strings.Builder{}, io.Discard); err != nil {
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

func TestParseArgs(t *testing.T) {
	for _, cmd := range []string{"on", "off"} {
		if got, err := parseArgs([]string{cmd}, io.Discard); err != nil || got != cmd {
			t.Errorf("parseArgs(%q) = %q, %v; want %q", cmd, got, err, cmd)
		}
	}

	for _, tt := range []struct {
		args []string
		want error
	}{
		{[]string{"-h"}, flag.ErrHelp},
		{[]string{"--help"}, flag.ErrHelp},
		{[]string{"-bogus"}, cli.ErrFlags},
		{nil, errUsage},
		{[]string{"on", "off"}, errUsage},
		{[]string{"maybe"}, errUsage},
	} {
		if _, err := parseArgs(tt.args, io.Discard); !errors.Is(err, tt.want) {
			t.Errorf("parseArgs(%q): err = %v, want %v", tt.args, err, tt.want)
		}
	}
}

func TestRunErrors(t *testing.T) {
	t.Chdir(t.TempDir())

	for _, args := range [][]string{nil, {"on", "off"}, {"maybe"}} {
		if err := run(args, &strings.Builder{}, io.Discard); !errors.Is(err, errUsage) {
			t.Errorf("run(%q): err = %v, want usage error", args, err)
		}
	}

	if err := run([]string{"on"}, &strings.Builder{}, io.Discard); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing package.json: err = %v", err)
	}

	for _, content := range []string{"[1, 2]", `{"a": `, `{"a": 1} {}`} {
		if err := os.WriteFile(fileName, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run([]string{"on"}, &strings.Builder{}, io.Discard); err == nil {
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
