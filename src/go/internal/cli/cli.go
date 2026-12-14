// Package cli holds the command-line plumbing shared by the commands: flag
// parsing that reports each problem once, and turning the error a command
// ends with into a message and an exit code.
//
// A command's main is just
//
//	func main() { cli.Exit("name", run(os.Args[1:])) }
//
// and run returns Usage errors for command lines it doesn't accept.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

var (
	// ErrUsage matches the errors made by Usage, and errors wrapping them.
	ErrUsage = errors.New("invalid usage")
	// ErrFlags matches the errors Parse returns for bad flags, which the
	// flag package has already reported.
	ErrFlags = errors.New("invalid flags")
)

// Usage returns an error reading "usage: " + synopsis, matching ErrUsage.
// Wrap it to say what's wrong first, e.g.
// fmt.Errorf("invalid port %q\n%w", arg, errUsage).
func Usage(synopsis string) error { return usageError("usage: " + synopsis) }

type usageError string

func (e usageError) Error() string      { return string(e) }
func (usageError) Is(target error) bool { return target == ErrUsage }

// FlagSet returns a flag set for the command name that writes to stderr
// and returns errors instead of exiting. Its usage message (for -h and bad
// flags) is the usage error followed by the flags, if there are any.
func FlagSet(name string, stderr io.Writer, usage error) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), usage)
		fs.PrintDefaults()
	}
	return fs
}

// Parse parses args with fs. The flag package has already reported any
// error, so apart from flag.ErrHelp (for -h) the error it returns wraps
// ErrFlags, which Exit doesn't print again.
func Parse(fs *flag.FlagSet, args []string) error {
	err := fs.Parse(args)
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrFlags, err)
}

// Exit ends the command prog with err: it returns when err is nil or
// flag.ErrHelp, and otherwise exits with the code from Report.
func Exit(prog string, err error) {
	if code := Report(os.Stderr, prog, err); code != 0 {
		os.Exit(code)
	}
}

// Report writes err to w and returns the exit code for it:
//
//   - nil, flag.ErrHelp: 0, nothing written
//   - ErrFlags: 2, nothing written (the flag package did)
//   - ErrUsage: 2, err as is, as it's mostly the usage line
//   - anything else: 1, err after "prog: "
func Report(w io.Writer, prog string, err error) int {
	switch {
	case err == nil || errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, ErrFlags):
		return 2
	case errors.Is(err, ErrUsage):
		_, _ = fmt.Fprintln(w, err)
		return 2
	default:
		_, _ = fmt.Fprintf(w, "%s: %v\n", prog, err)
		return 1
	}
}
