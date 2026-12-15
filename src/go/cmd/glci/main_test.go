package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
)

var base = time.Date(2026, time.November, 6, 9, 56, 0, 0, time.UTC)

// logBuilder writes a GitLab job log with FF_TIMESTAMPS prefixes.
type logBuilder struct{ strings.Builder }

func (b *logBuilder) line(sec int, content string) {
	ts := base.Add(time.Duration(sec) * time.Second).Format("2006-01-02T15:04:05.000000Z")
	fmt.Fprintf(&b.Builder, "%s 00O %s\n", ts, content)
}

func marker(kind string, sec int, name string) string {
	return fmt.Sprintf("section_%s:%d:%s\r\x1b[0K", kind, base.Unix()+int64(sec), name)
}

func cmd(s string) string { return "\x1b[32;1m$ " + s + "\x1b[0;m" }

func timestampedLog() string {
	var b logBuilder
	b.line(0, "Running with gitlab-runner 17.5.0 (abc123)")
	b.line(1, marker("start", 1, "prepare_executor")+"\x1b[0K\x1b[36;1mPreparing the \"docker\" executor\x1b[0;m")
	b.line(2, "Using docker executor with image golang:1.27 ...")
	b.line(5, marker("end", 5, "prepare_executor"))
	b.line(5, marker("start", 5, "step_script")+"\x1b[0K\x1b[36;1mExecuting \"step_script\" stage\x1b[0;m")
	b.line(6, cmd("buildah bud ."))
	b.line(7, "[1/2] STEP 1/2: FROM golang:1.27 AS build")
	b.line(8, "[1/2] STEP 2/2: RUN make")
	b.line(18, "[2/2] STEP 1/1: FROM alpine:3.20")
	b.line(19, "[2/2] COMMIT registry.example.com/img")
	b.line(20, "Successfully tagged registry.example.com/img")
	b.line(21, cmd("go test ./..."))
	b.line(20, cmd("echo late")) // out of order, must not go back in time
	b.line(46, marker("end", 46, "step_script"))
	b.line(47, "Job succeeded")
	return b.String()
}

// find returns the first node (depth-first) whose label is label.
func find(n *node, label string) *node {
	for _, c := range n.children {
		if c.label == label || c.key == label {
			return c
		}
		if m := find(c, label); m != nil {
			return m
		}
	}
	return nil
}

func TestParseTimestamped(t *testing.T) {
	j, err := parse(strings.NewReader(timestampedLog()))
	if err != nil {
		t.Fatal(err)
	}

	if !j.timestamped {
		t.Error("timestamped = false, want true")
	}
	if j.status != "succeeded" || j.runner != "gitlab-runner 17.5.0 (abc123)" || j.image != "golang:1.27" {
		t.Errorf("metadata = %q, %q, %q", j.status, j.runner, j.image)
	}
	if got := j.root.duration(); got != 47*time.Second {
		t.Errorf("total = %v, want 47s", got)
	}

	for _, tt := range []struct {
		label string
		start int
		dur   int
	}{
		{"prepare_executor", 1, 4},
		{"step_script", 5, 41},
		{"$ buildah bud .", 6, 15},
		{"[1/2] build", 7, 11},
		{"STEP 1/2: FROM golang:1.27 AS build", 7, 1},
		{"STEP 2/2: RUN make", 8, 10},
		{"[2/2] alpine:3.20", 18, 3},
		{"COMMIT registry.example.com/img", 19, 2},
		{"$ go test ./...", 21, 0},
		{"$ echo late", 21, 25},
	} {
		n := find(j.root, tt.label)
		if n == nil {
			t.Errorf("node %q not found", tt.label)
			continue
		}
		if got := n.start.Sub(base); got != time.Duration(tt.start)*time.Second {
			t.Errorf("%q starts at +%v, want +%ds", tt.label, got, tt.start)
		}
		if got := n.duration(); got != time.Duration(tt.dur)*time.Second {
			t.Errorf("%q takes %v, want %ds", tt.label, got, tt.dur)
		}
	}

	if n := find(j.root, "prepare_executor"); n != nil && n.label != `Preparing the "docker" executor` {
		t.Errorf("section header = %q", n.label)
	}
}

func TestParseSectionsOnly(t *testing.T) {
	log := strings.Join([]string{
		"Running with gitlab-runner 17.5.0 (abc123)",
		"",
		marker("start", 0, "prepare_executor") + "Preparing",
		marker("end", 10, "prepare_executor"),
		marker("start", 10, "step_script") + "Executing",
		"$ make test", // untimed, so not tracked as a command
		marker("end", 100, "step_script"),
		"ERROR: Job failed: exit code 1",
	}, "\r\n") // CRLF line endings, as from a Windows copy/paste

	j, err := parse(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	if j.timestamped {
		t.Error("timestamped = true, want false")
	}
	if j.status != "failed: exit code 1" {
		t.Errorf("status = %q", j.status)
	}
	if len(j.root.children) != 2 {
		t.Fatalf("root has %d children, want 2 sections", len(j.root.children))
	}
	for i, want := range []time.Duration{10 * time.Second, 90 * time.Second} {
		if c := j.root.children[i]; c.duration() != want || len(c.children) != 0 {
			t.Errorf("section %q: %v with %d children, want %v and none", c.key, c.duration(), len(c.children), want)
		}
	}
}

func TestHasTimestamps(t *testing.T) {
	ts := "2026-11-06T09:56:17.175155Z 00O hello"
	for _, tt := range []struct {
		log  string
		want bool
	}{
		{ts + "\n", true},
		{"\n\n" + ts + "\n", true},
		{"pasted header\nanother one\n" + ts + "\n", true},
		{strings.Repeat("x\n", detectLines) + ts + "\n", false},
		{"no timestamps\n", false},
		{"", false},
	} {
		if got := hasTimestamps(tt.log); got != tt.want {
			t.Errorf("hasTimestamps(%q) = %v, want %v", tt.log, got, tt.want)
		}
	}
}

func TestFmtDur(t *testing.T) {
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{0, "0.0s"},
		{1250 * time.Millisecond, "1.3s"},
		{59940 * time.Millisecond, "59.9s"},
		{59960 * time.Millisecond, "1m00s"},
		{90 * time.Second, "1m30s"},
		{3599600 * time.Millisecond, "1h00m00s"},
		{3723 * time.Second, "1h02m03s"},
	} {
		if got := fmtDur(tt.d); got != tt.want {
			t.Errorf("fmtDur(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

func TestFmtOffset(t *testing.T) {
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{0, "+0:00"},
		{65900 * time.Millisecond, "+1:05"},
		{3723 * time.Second, "+1:02:03"},
	} {
		if got := fmtOffset(tt.d); got != tt.want {
			t.Errorf("fmtOffset(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

func TestTruncate(t *testing.T) {
	if got := truncate("héllo", 5); got != "héllo" {
		t.Errorf("truncate fits: %q", got)
	}
	if got := truncate("héllo world", 5); got != "héll…" {
		t.Errorf("truncate long: %q", got)
	}
}

func TestParseArgs(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{"job.log"}, "job.log"},
		{[]string{"-"}, "-"}, // stdin, not a flag
		{[]string{"--", "-job.log"}, "-job.log"},
	} {
		got, err := parseArgs(tt.args, io.Discard)
		if err != nil || got != tt.want {
			t.Errorf("parseArgs(%q) = %q, %v; want %q", tt.args, got, err, tt.want)
		}
	}

	for _, tt := range []struct {
		args []string
		want error
	}{
		{[]string{"-h"}, flag.ErrHelp},
		{[]string{"--help"}, flag.ErrHelp},
		{[]string{"-bogus"}, cli.ErrFlags},
		{nil, errUsage},
		{[]string{"a", "b"}, errUsage},
	} {
		if _, err := parseArgs(tt.args, io.Discard); !errors.Is(err, tt.want) {
			t.Errorf("parseArgs(%q): err = %v, want %v", tt.args, err, tt.want)
		}
	}
}

func TestRun(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"-"}, strings.NewReader(timestampedLog()), &out, io.Discard, false); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{
		"Status:  succeeded",
		"Image:   golang:1.27",
		"Total:   47.0s",
		"Slowest:",
		"[1/2] build STEP 2/2: RUN make", // steps are shown with their stage
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output is missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "\x1b[") {
		t.Errorf("output has color codes with color disabled:\n%s", s)
	}

	// The same log from a file.
	path := filepath.Join(t.TempDir(), "job.log")
	if err := os.WriteFile(path, []byte(timestampedLog()), 0o600); err != nil {
		t.Fatal(err)
	}
	var fromFile strings.Builder
	if err := run([]string{path}, nil, &fromFile, io.Discard, false); err != nil {
		t.Fatal(err)
	}
	if fromFile.String() != s {
		t.Error("output from file differs from output from stdin")
	}
}

func TestRunErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"a", "b"}} {
		if err := run(args, nil, &strings.Builder{}, io.Discard, false); !errors.Is(err, errUsage) {
			t.Errorf("run(%q): err = %v, want usage error", args, err)
		}
	}
	if err := run([]string{filepath.Join(t.TempDir(), "missing.log")}, nil, &strings.Builder{}, io.Discard, false); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: err = %v", err)
	}
	if err := run([]string{"-"}, strings.NewReader("just some text\n"), &strings.Builder{}, io.Discard, false); err == nil {
		t.Error("not a job log: want error")
	}
}
