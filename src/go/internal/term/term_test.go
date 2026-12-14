package term

import (
	"os"
	"path/filepath"
	"testing"
)

func TestColorEnabled(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if ColorEnabled(f) {
		t.Error("regular file reported as a terminal")
	}

	// A character device, but not a terminal.
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	if ColorEnabled(null) {
		t.Errorf("%s reported as a terminal", os.DevNull)
	}
}

func TestColorEnabledEnv(t *testing.T) {
	terminal := func() bool { return true }
	for _, tt := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{"TERM": "xterm-256color"}, true},
		{map[string]string{}, true}, // no TERM, e.g. a Windows console
		{map[string]string{"TERM": "xterm-256color", "NO_COLOR": "1"}, false},
		{map[string]string{"TERM": "dumb"}, false},
	} {
		getenv := func(k string) string { return tt.env[k] }
		if got := colorEnabled(getenv, terminal); got != tt.want {
			t.Errorf("colorEnabled(%v) on a terminal = %v, want %v", tt.env, got, tt.want)
		}
	}
	if colorEnabled(func(string) string { return "" }, func() bool { return false }) {
		t.Error("colorEnabled on a non-terminal = true, want false")
	}
}

func TestColorize(t *testing.T) {
	if got := Colorize("", "x"); got != "x" {
		t.Errorf("Colorize(\"\", x) = %q, want %q", got, "x")
	}
	if got, want := Colorize(Red, "x"), Red+"x"+Reset; got != want {
		t.Errorf("Colorize(Red, x) = %q, want %q", got, want)
	}
}

func TestVisibleWidth(t *testing.T) {
	for s, want := range map[string]int{
		"":                               0,
		"abc":                            3,
		"héllo…":                         6, // runes, not bytes
		Red + "ab" + Reset:               2,
		"x" + Colorize(Yellow, "") + "y": 2,
		"\x1b[1;38;5;208mbold\x1b[0m":    4, // parameters with ";"
		"\x1b[31":                        0, // cut off: the rest is the sequence
	} {
		if got := VisibleWidth(s); got != want {
			t.Errorf("VisibleWidth(%q) = %d, want %d", s, got, want)
		}
	}
}

func TestPad(t *testing.T) {
	red := Colorize(Red, "ab")
	for _, tt := range []struct{ got, want string }{
		{PadRight("ab", 4), "ab  "},
		{PadRight(red, 4), red + "  "},
		{PadRight("héllo", 6), "héllo "},
		{PadRight("toolong", 3), "toolong"},
		{PadLeft("ab", 4), "  ab"},
		{PadLeft(red, 4), "  " + red},
		{PadLeft("ab", 0), "ab"},
	} {
		if tt.got != tt.want {
			t.Errorf("got %q, want %q", tt.got, tt.want)
		}
	}
}
