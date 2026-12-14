// Package term holds the small terminal helpers shared by the commands:
// color detection and ANSI color codes.
package term

import (
	"os"

	xterm "golang.org/x/term"
)

// ANSI color codes.
const (
	Red    = "\x1b[31m"
	Yellow = "\x1b[33m"
	Reset  = "\x1b[0m"
)

// ColorEnabled reports whether output to f should be colored: f is a
// terminal, NO_COLOR is unset (https://no-color.org) and TERM isn't "dumb".
func ColorEnabled(f *os.File) bool {
	return colorEnabled(os.Getenv, func() bool {
		return xterm.IsTerminal(int(f.Fd())) // #nosec G115 -- a file descriptor fits in an int
	})
}

// colorEnabled is ColorEnabled with the environment and the terminal check
// passed in, so tests can fake a terminal. isTerminal is only called when
// the environment allows color.
func colorEnabled(getenv func(string) string, isTerminal func() bool) bool {
	if getenv("NO_COLOR") != "" || getenv("TERM") == "dumb" {
		return false
	}
	return isTerminal()
}

// Colorize wraps s in color, or returns s unchanged when color is empty.
func Colorize(color, s string) string {
	if color == "" {
		return s
	}
	return color + s + Reset
}
