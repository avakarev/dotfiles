// Package term holds the small terminal helpers shared by the commands:
// color detection, ANSI color codes and padding for aligned columns.
package term

import (
	"os"
	"strings"
	"unicode/utf8"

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

// VisibleWidth returns the number of characters (runes) s takes up on a
// terminal, not counting ANSI escape sequences like the colors above. Wide
// characters (CJK, emoji) count as one.
func VisibleWidth(s string) int {
	n := 0
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			// A CSI sequence: parameter and intermediate bytes, then one
			// final byte in 0x40-0x7e (e.g. the "m" of "\x1b[31m").
			i += 2
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		n++
	}
	return n
}

// PadRight pads s with spaces on the right to width visible characters,
// so it lines up in a column even when it's colored.
func PadRight(s string, width int) string {
	return s + strings.Repeat(" ", max(width-VisibleWidth(s), 0))
}

// PadLeft pads s with spaces on the left to width visible characters, for
// right-aligned columns such as numbers.
func PadLeft(s string, width int) string {
	return strings.Repeat(" ", max(width-VisibleWidth(s), 0)) + s
}
