package cli

import (
	"errors"
	"flag"
	"fmt"
	"strings"
	"testing"
)

func TestUsage(t *testing.T) {
	errUsage := Usage("prog [dir]")
	if got := errUsage.Error(); got != "usage: prog [dir]" {
		t.Errorf("Usage(...) = %q", got)
	}
	wrapped := fmt.Errorf("invalid port %q\n%w", "x", errUsage)
	for _, err := range []error{errUsage, wrapped} {
		if !errors.Is(err, ErrUsage) || !errors.Is(err, errUsage) {
			t.Errorf("%q doesn't match ErrUsage and the usage error", err)
		}
	}
	if errors.Is(errUsage, Usage("other")) {
		t.Error("usage errors of different commands match")
	}
	if errors.Is(errors.New("usage: prog [dir]"), ErrUsage) {
		t.Error("a plain error matches ErrUsage")
	}
}

func TestParse(t *testing.T) {
	errUsage := Usage("prog [-v] [dir]")
	for _, tt := range []struct {
		args    []string
		want    error
		wantOut []string // what the flag package writes
	}{
		{[]string{"dir"}, nil, nil},
		{[]string{"-v", "dir"}, nil, nil},
		{[]string{"-h"}, flag.ErrHelp, []string{"usage: prog [-v] [dir]\n", "-v\tverbose"}},
		{[]string{"-bogus"}, ErrFlags, []string{"flag provided but not defined: -bogus\n", "usage: prog [-v] [dir]\n"}},
	} {
		var out strings.Builder
		fs := FlagSet("prog", &out, errUsage)
		fs.Bool("v", false, "verbose")
		err := Parse(fs, tt.args)
		if !errors.Is(err, tt.want) || (tt.want == nil) != (err == nil) {
			t.Errorf("Parse(%q) = %v, want %v", tt.args, err, tt.want)
		}
		for _, want := range tt.wantOut {
			if !strings.Contains(out.String(), want) {
				t.Errorf("Parse(%q) wrote %q, want it to contain %q", tt.args, out.String(), want)
			}
		}
		if tt.wantOut == nil && out.Len() > 0 {
			t.Errorf("Parse(%q) wrote %q, want nothing", tt.args, out.String())
		}
	}
}

func TestReport(t *testing.T) {
	errUsage := Usage("prog [dir]")
	for _, tt := range []struct {
		err  error
		code int
		out  string
	}{
		{nil, 0, ""},
		{flag.ErrHelp, 0, ""},
		{fmt.Errorf("%w: %w", ErrFlags, errors.New("bad flag")), 2, ""},
		{errUsage, 2, "usage: prog [dir]\n"},
		{fmt.Errorf("invalid port %q\n%w", "x", errUsage), 2, "invalid port \"x\"\nusage: prog [dir]\n"},
		{errors.New("boom"), 1, "prog: boom\n"},
	} {
		var out strings.Builder
		if code := Report(&out, "prog", tt.err); code != tt.code || out.String() != tt.out {
			t.Errorf("Report(%v) = %d, wrote %q; want %d, %q", tt.err, code, out.String(), tt.code, tt.out)
		}
	}
}
