package main

import (
	"errors"
	"flag"
	"io"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
)

func TestDistribute(t *testing.T) {
	for _, tt := range []struct {
		hours float64
		n     int
	}{
		{16, 21}, // used to put -4.0h on the last day
		{16, 22}, // used to put 5.5h on the last day
		{40, 20},
		{10.3, 7},
		{0.9, 10},
		{0, 5},
		{3, 1},
		{100, 23},
	} {
		days := distribute(tt.hours, tt.n)
		if len(days) != tt.n {
			t.Fatalf("distribute(%v, %d): got %d days", tt.hours, tt.n, len(days))
		}

		sum, even := 0.0, tt.hours/float64(tt.n)
		for i, d := range days {
			sum += d
			if d < 0 {
				t.Errorf("distribute(%v, %d): day %d is negative: %v", tt.hours, tt.n, i, d)
			}
			if math.Abs(d-even) > 0.5+1e-9 {
				t.Errorf("distribute(%v, %d): day %d = %v, more than 0.5h off %v", tt.hours, tt.n, i, d, even)
			}
			if i < tt.n-1 && d != roundToHalf(d) {
				t.Errorf("distribute(%v, %d): day %d = %v is not a multiple of 0.5", tt.hours, tt.n, i, d)
			}
		}
		if math.Abs(sum-tt.hours) > 1e-9 {
			t.Errorf("distribute(%v, %d): sum = %v, want %v", tt.hours, tt.n, sum, tt.hours)
		}
	}
}

func TestParseMonth(t *testing.T) {
	now := time.Date(2026, time.December, 14, 0, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		in    string
		year  int
		month time.Month
		ok    bool
	}{
		{"", 2026, time.December, true},
		{"3", 2026, time.March, true},
		{"2027-01", 2027, time.January, true},
		{"0", 0, 0, false},
		{"13", 0, 0, false},
		{"jan", 0, 0, false},
		{"2027-13", 0, 0, false},
	} {
		year, month, err := parseMonth(tt.in, now)
		if (err == nil) != tt.ok {
			t.Errorf("parseMonth(%q): err = %v, want ok = %v", tt.in, err, tt.ok)
			continue
		}
		if tt.ok && (year != tt.year || month != tt.month) {
			t.Errorf("parseMonth(%q) = %d-%02d, want %d-%02d", tt.in, year, month, tt.year, tt.month)
		}
	}
}

func TestParseProjects(t *testing.T) {
	got, err := parseProjects(" Code:40, Meeting : 10.5 ,, Ops:Infra:2 ")
	if err != nil {
		t.Fatal(err)
	}
	want := []project{{"Code", 40}, {"Meeting", 10.5}, {"Ops:Infra", 2}}
	if !slices.Equal(got, want) {
		t.Errorf("parseProjects = %v, want %v", got, want)
	}

	for _, in := range []string{"", " , ", "Code", "Code:4O", ":4", "Code:-1", "Code:NaN", "Code:Inf"} {
		if _, err := parseProjects(in); err == nil {
			t.Errorf("parseProjects(%q): want error", in)
		}
	}
}

func TestParseDays(t *testing.T) {
	got, err := parseDays("3, 5,,31", 31)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || !got[3] || !got[5] || !got[31] {
		t.Errorf("parseDays = %v, want 3, 5 and 31", got)
	}

	for _, in := range []string{"0", "32", "x", "3,x"} {
		if _, err := parseDays(in, 31); err == nil {
			t.Errorf("parseDays(%q, 31): want error", in)
		}
	}
	if _, err := parseDays("30", 28); err == nil {
		t.Error("parseDays(30, 28): want error")
	}
}

func TestWorkingDays(t *testing.T) {
	// February 2027 starts on a Monday: 20 weekdays.
	if got := workingDays(2027, time.February, nil); len(got) != 20 {
		t.Errorf("workingDays(2027-02) = %d days, want 20", len(got))
	}
	got := workingDays(2027, time.February, map[int]bool{1: true, 6: true})
	if len(got) != 19 || got[0] != 2 {
		t.Errorf("workingDays(2027-02, excl 1,6) = %v, want 19 days starting on the 2nd", got)
	}
	if got := daysIn(2028, time.February); got != 29 {
		t.Errorf("daysIn(2028-02) = %d, want 29", got)
	}
}

func TestRun(t *testing.T) {
	now := time.Date(2026, time.December, 14, 0, 0, 0, 0, time.UTC)
	in := strings.NewReader("2027-02\nCode:16, Meet:3\n1") // final newline is optional

	var out strings.Builder
	if err := run(nil, in, &out, io.Discard, now); err != nil {
		t.Fatal(err)
	}

	s := out.String()
	for _, want := range []string{
		"--- OVERVIEW: February 2027",
		"Day 01 (Mon): [EXCLUDED]",
		"Day 06 (Sat): [WEEKEND]",
		"Day 02 (Tue): Code: ",
		"Total (19 working days): Code: 16.0h | Meet: 3.0h",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output is missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, ": -") {
		t.Errorf("output has negative hours:\n%s", s)
	}
}

func TestRunErrors(t *testing.T) {
	now := time.Date(2026, time.December, 14, 0, 0, 0, 0, time.UTC)
	for _, in := range []string{
		"13\nCode:1\n\n", // bad month
		"\n\n\n",         // no projects
		"\nCode:4O\n\n",  // bad hours
		"\nCode:4\n32\n", // day out of range
		"",               // EOF before any project
	} {
		if err := run(nil, strings.NewReader(in), &strings.Builder{}, io.Discard, now); err == nil {
			t.Errorf("run(%q): want error", in)
		}
	}
}

func TestParseArgs(t *testing.T) {
	if err := parseArgs(nil, io.Discard); err != nil {
		t.Errorf("parseArgs(nil): err = %v, want nil", err)
	}

	for _, tt := range []struct {
		args []string
		want error
	}{
		{[]string{"-h"}, flag.ErrHelp},
		{[]string{"--help"}, flag.ErrHelp},
		{[]string{"-bogus"}, cli.ErrFlags},
		{[]string{"12"}, errUsage}, // the month is asked for, not an argument
	} {
		if err := parseArgs(tt.args, io.Discard); !errors.Is(err, tt.want) {
			t.Errorf("parseArgs(%q): err = %v, want %v", tt.args, err, tt.want)
		}
	}

	// -h must not start asking questions.
	var out strings.Builder
	if err := run([]string{"-h"}, strings.NewReader("12\nCode:1\n\n"), &out, io.Discard, time.Now()); !errors.Is(err, flag.ErrHelp) || out.Len() != 0 {
		t.Errorf("run(-h): err = %v, output %q; want flag.ErrHelp and no output", err, out.String())
	}
}
