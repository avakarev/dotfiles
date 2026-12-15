// Command distro is a small utility that helps distribute a time budget over
// a month. It asks for a month, per-project hour totals and days to exclude,
// then spreads each project's hours across the remaining working days
// (weekends are skipped) in 30-minute steps. Rounding is carried over from
// day to day, so no day is off by more than 30 minutes from an even split
// and each project's days add up to exactly its total.
//
// Usage:
//
//	distro
//
// All input is read interactively from stdin: the month as "12" (current
// year) or "2027-01", projects as "Code:40, Meeting:10" and excluded days as
// "3,5".
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
)

// Project is a named number of hours to distribute over the month.
type Project struct {
	Name  string
	Hours float64
}

var errUsage = cli.Usage("distro")

func main() { cli.Exit("distro", run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, time.Now())) }

func run(args []string, r io.Reader, w, stderr io.Writer, now time.Time) error {
	if err := parseArgs(args, stderr); err != nil {
		return err
	}
	in := bufio.NewReader(r)

	// 1. Inputs
	line, err := ask(w, in, fmt.Sprintf("Enter month [1-12 or YYYY-MM] (default %s): ", now.Format("2006-01")))
	if err != nil {
		return err
	}
	year, month, err := parseMonth(line, now)
	if err != nil {
		return err
	}

	if line, err = ask(w, in, "Enter projects (e.g., Code:40, Meeting:10)\n> "); err != nil {
		return err
	}
	projects, err := parseProjects(line)
	if err != nil {
		return err
	}

	if line, err = ask(w, in, "Enter days to exclude (e.g., 3,5): "); err != nil {
		return err
	}
	exclusions, err := parseDays(line, daysIn(year, month))
	if err != nil {
		return err
	}

	// 2. Setup Calendar
	days := workingDays(year, month, exclusions)
	if len(days) == 0 {
		_, err := io.WriteString(w, "No working days found.\n")
		return err
	}

	plan := make([][]float64, len(projects)) // plan[project][working day]
	for i, p := range projects {
		plan[i] = distribute(p.Hours, len(days))
	}

	// 3. Print Overview
	var b strings.Builder
	fmt.Fprintf(&b, "\n--- OVERVIEW: %s %d (Rounded to 30m) ---\n", month, year)
	b.WriteString(strings.Repeat("=", 60) + "\n")

	next := 0 // index into days
	for d := 1; d <= daysIn(year, month); d++ {
		date := time.Date(year, month, d, 0, 0, 0, 0, time.UTC)
		dayStr := fmt.Sprintf("Day %02d (%s)", d, date.Weekday().String()[:3])

		switch {
		case isWeekend(date):
			fmt.Fprintf(&b, "%s: [WEEKEND]\n", dayStr)
		case exclusions[d]:
			fmt.Fprintf(&b, "%s: [EXCLUDED]\n", dayStr)
		default:
			items := make([]string, len(projects))
			for i, p := range projects {
				items[i] = fmt.Sprintf("%s: %.1fh", p.Name, plan[i][next])
			}
			fmt.Fprintf(&b, "%s: %s\n", dayStr, strings.Join(items, " | "))
			next++
		}
	}

	b.WriteString(strings.Repeat("=", 60) + "\n")
	totals := make([]string, len(projects))
	for i, p := range projects {
		totals[i] = fmt.Sprintf("%s: %.1fh", p.Name, p.Hours)
	}
	fmt.Fprintf(&b, "Total (%d working days): %s\n", len(days), strings.Join(totals, " | "))

	_, err = io.WriteString(w, b.String())
	return err
}

// parseArgs checks the command line, which takes no arguments since all
// input is read from stdin. Flag errors and -h are reported to stderr by the
// flag package.
func parseArgs(args []string, stderr io.Writer) error {
	flags := cli.FlagSet("distro", stderr, errUsage)
	if err := cli.Parse(flags, args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errUsage
	}
	return nil
}

// ask writes prompt to w and reads one line of input. A missing final
// newline (EOF) is fine.
func ask(w io.Writer, r *bufio.Reader, prompt string) (string, error) {
	if _, err := io.WriteString(w, prompt); err != nil {
		return "", err
	}
	s, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// parseMonth parses "" (the month of now), "1".."12" (in the year of now) or
// "YYYY-MM".
func parseMonth(s string, now time.Time) (int, time.Month, error) {
	if s == "" {
		return now.Year(), now.Month(), nil
	}
	if strings.Contains(s, "-") {
		t, err := time.Parse("2006-01", s)
		if err != nil {
			return 0, 0, fmt.Errorf("month %q: want 1-12 or YYYY-MM", s)
		}
		return t.Year(), t.Month(), nil
	}
	m, err := strconv.Atoi(s)
	if err != nil || m < 1 || m > 12 {
		return 0, 0, fmt.Errorf("month %q: want 1-12 or YYYY-MM", s)
	}
	return now.Year(), time.Month(m), nil
}

// parseProjects parses "Name:hours, Name:hours". The name may itself contain
// ":", only the last one separates the hours.
func parseProjects(s string) ([]Project, error) {
	var projects []Project
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		i := strings.LastIndex(part, ":")
		if i < 0 {
			return nil, fmt.Errorf("project %q: want Name:hours", part)
		}
		name := strings.TrimSpace(part[:i])
		if name == "" {
			return nil, fmt.Errorf("project %q: name is empty", part)
		}
		hours, err := strconv.ParseFloat(strings.TrimSpace(part[i+1:]), 64)
		if err != nil || hours < 0 || math.IsInf(hours, 0) || math.IsNaN(hours) {
			return nil, fmt.Errorf("project %q: hours must be a non-negative number", part)
		}
		projects = append(projects, Project{Name: name, Hours: hours})
	}
	if len(projects) == 0 {
		return nil, errors.New("no projects given")
	}
	return projects, nil
}

// parseDays parses a comma-separated list of days of the month in 1..maxDay.
func parseDays(s string, maxDay int) (map[int]bool, error) {
	days := make(map[int]bool)
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		d, err := strconv.Atoi(part)
		if err != nil || d < 1 || d > maxDay {
			return nil, fmt.Errorf("day %q: want a number between 1 and %d", part, maxDay)
		}
		days[d] = true
	}
	return days, nil
}

// daysIn returns the number of days in the given month.
func daysIn(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func isWeekend(t time.Time) bool {
	return t.Weekday() == time.Saturday || t.Weekday() == time.Sunday
}

// workingDays returns the days of the month that are neither weekend days nor
// excluded.
func workingDays(year int, month time.Month, exclusions map[int]bool) []int {
	var days []int
	for d := 1; d <= daysIn(year, month); d++ {
		if !isWeekend(time.Date(year, month, d, 0, 0, 0, 0, time.UTC)) && !exclusions[d] {
			days = append(days, d)
		}
	}
	return days
}

// distribute splits hours over n days in 30-minute steps. It rounds the
// running total rather than each day, so the error doesn't accumulate: days
// stay close to hours/n, no day is negative, and the last day takes whatever
// remains (which is only off the 30-minute grid when hours is) so the days
// add up to exactly hours.
func distribute(hours float64, n int) []float64 {
	out := make([]float64, n)
	limit := math.Floor(hours*2) / 2 // running total cap before the last day
	prev := 0.0
	for i := 1; i <= n; i++ {
		cum := hours
		if i < n {
			cum = min(roundToHalf(hours*float64(i)/float64(n)), limit)
		}
		out[i-1] = cum - prev
		prev = cum
	}
	return out
}

// roundToHalf rounds a float to the nearest 0.5.
func roundToHalf(n float64) float64 {
	return math.Round(n*2) / 2
}
