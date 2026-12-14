// Package term holds the small terminal helpers shared by the commands:
// color detection and ANSI color codes.
package term

import "os"

// ANSI color codes.
const (
	Red    = "\x1b[31m"
	Yellow = "\x1b[33m"
	Reset  = "\x1b[0m"
)

// ColorEnabled reports whether f is a terminal and NO_COLOR is unset
// (https://no-color.org).
func ColorEnabled(f *os.File) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// Colorize wraps s in color, or returns s unchanged when color is empty.
func Colorize(color, s string) string {
	if color == "" {
		return s
	}
	return color + s + Reset
}
