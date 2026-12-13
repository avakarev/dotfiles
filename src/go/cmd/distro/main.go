// Command distro is a small utility that helps distribute a time budget over
// a month. It asks for a month, per-project hour totals and days to exclude,
// then spreads each project's hours evenly across the remaining working days
// (weekends are skipped), rounded to 30 minutes. The last working day absorbs
// the rounding remainder so the totals match exactly.
//
// Usage:
//
//	distro
//
// All input is read interactively from stdin, e.g. projects as
// "Code:40, Meeting:10" and excluded days as "3,5".
package main

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
)

type Project struct {
	Name  string
	Hours float64
}

// roundToHalf rounds a float to the nearest 0.5
func roundToHalf(n float64) float64 {
	return math.Round(n*2) / 2
}

func main() {
	reader := bufio.NewReader(os.Stdin)
	now := time.Now()

	// 1. Inputs
	fmt.Printf("Enter month [1-12] (default %d): ", int(now.Month()))
	monthInput, _ := reader.ReadString('\n')
	month := int(now.Month())
	if m, err := strconv.Atoi(strings.TrimSpace(monthInput)); err == nil && m >= 1 && m <= 12 {
		month = m
	}

	fmt.Println("Enter projects (e.g., Code:40, Meeting:10)")
	fmt.Print("> ")
	projInput, _ := reader.ReadString('\n')
	projects := parseProjects(projInput)

	fmt.Print("Enter days to exclude (e.g., 3,5): ")
	excludeInput, _ := reader.ReadString('\n')
	exclusions := make(map[int]bool)
	for _, p := range strings.Split(strings.TrimSpace(excludeInput), ",") {
		if d, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
			exclusions[d] = true
		}
	}

	// 2. Setup Calendar
	year := now.Year()
	firstDay := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.Local)
	lastDayOfMonth := firstDay.AddDate(0, 1, -1)

	var workingDays []int
	for d := 1; d <= lastDayOfMonth.Day(); d++ {
		curr := time.Date(year, time.Month(month), d, 0, 0, 0, 0, time.Local)
		if curr.Weekday() != time.Saturday && curr.Weekday() != time.Sunday && !exclusions[d] {
			workingDays = append(workingDays, d)
		}
	}

	if len(workingDays) == 0 {
		fmt.Println("No working days found.")
		return
	}

	// 3. Print Overview
	fmt.Printf("\n--- OVERVIEW: %s %d (Rounded to 30m) ---\n", firstDay.Month(), year)
	fmt.Println(strings.Repeat("=", 60))

	for d := 1; d <= lastDayOfMonth.Day(); d++ {
		curr := time.Date(year, time.Month(month), d, 0, 0, 0, 0, time.Local)
		dayStr := fmt.Sprintf("Day %02d (%s)", d, curr.Weekday().String()[:3])

		if curr.Weekday() == time.Saturday || curr.Weekday() == time.Sunday {
			fmt.Printf("%s: [WEEKEND]\n", dayStr)
			continue
		}
		if exclusions[d] {
			fmt.Printf("%s: [EXCLUDED]\n", dayStr)
			continue
		}

		// Calculate hours for this day
		var dailyItems []string
		isLastDay := d == workingDays[len(workingDays)-1]

		for _, p := range projects {
			dailyRaw := p.Hours / float64(len(workingDays))
			dailyRounded := roundToHalf(dailyRaw)

			// If it's the last working day, adjust to ensure total matches exactly
			if isLastDay {
				usedSoFar := dailyRounded * float64(len(workingDays)-1)
				dailyRounded = p.Hours - usedSoFar
			}

			dailyItems = append(dailyItems, fmt.Sprintf("%s: %.1fh", p.Name, dailyRounded))
		}
		fmt.Printf("%s: %s\n", dayStr, strings.Join(dailyItems, " | "))
	}
}

func parseProjects(input string) []Project {
	var projs []Project
	parts := strings.Split(strings.TrimSpace(input), ",")
	for _, part := range parts {
		kv := strings.Split(part, ":")
		if len(kv) == 2 {
			name := strings.TrimSpace(kv[0])
			hours, _ := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64)
			projs = append(projs, Project{Name: name, Hours: hours})
		}
	}
	return projs
}
