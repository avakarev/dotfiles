package term

import (
	"os"
	"path/filepath"
	"testing"
)

func TestColorEnabled(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	t.Setenv("NO_COLOR", "")
	if ColorEnabled(f) {
		t.Error("regular file reported as a terminal")
	}

	t.Setenv("NO_COLOR", "1")
	if ColorEnabled(os.Stdout) {
		t.Error("NO_COLOR is set, want color disabled")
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
