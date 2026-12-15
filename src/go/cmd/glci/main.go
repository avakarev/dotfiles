// Command glci analyzes a GitLab CI job log and prints where the time went:
// runner sections (prepare_executor, get_sources, step_script, ...), the
// script commands inside them and, for container builds, the build stages
// and steps (buildah/podman `[1/3] STEP 2/20: ...`, docker `Step 2/20 : ...`).
//
// Usage:
//
//	glci <job-log-file>
//	glci - < job.log
//
// Per-command timing needs the per-line timestamps GitLab adds when the
// FF_TIMESTAMPS feature flag is on. Without them only section timing (1s
// resolution, taken from the section markers) is reported.
//
// Note that the runner flushes job output in batches, so timestamps of
// individual lines (and thus short durations) are approximate.
package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
	"github.com/avakarev/dotfiles/src/go/internal/term"
)

type kind int

const (
	kindRoot kind = iota
	kindSection
	kindCommand
	kindStage
	kindStep
)

// node is a timed span of the job: a section, a command, a build stage or a
// build step. Children are kept in the order they appear, i.e. chronological.
type node struct {
	kind     kind
	key      string // section name or build stage prefix like "[1/3]"
	label    string
	start    time.Time
	end      time.Time
	parent   *node
	children []*node
}

func (n *node) duration() time.Duration { return n.end.Sub(n.start) }

type job struct {
	root        *node
	runner      string
	image       string
	status      string
	first, last time.Time
	timestamped bool
}

var (
	// "<timestamp> <stream><O|E><' '|'+'><content>", where '+' marks a
	// continuation of the previous line, e.g.
	// 2026-11-06T09:56:17.175155Z 00O+content
	tsLineRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z) [0-9a-f]{2}[OE]([ +]?)(.*)$`)
	ansiRe   = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	markerRe = regexp.MustCompile(`section_(start|end):(\d+):([A-Za-z0-9_.\-]+)(?:\[[^\]]*\])?`)
	imageRe  = regexp.MustCompile(`executor with image (\S+)`)
	// buildah/podman: "[1/3] STEP 2/20: ARG x", "STEP 2/5: ARG x", "[3/3] COMMIT img"
	// docker legacy builder: "Step 2/5 : ARG x"
	stepRe = regexp.MustCompile(`^(\[\d+/\d+\] )?((?:STEP|Step) \d+/\d+ ?: .*|COMMIT\b.*)$`)
	fromRe = regexp.MustCompile(`(?i)^(?:STEP|Step) \d+/\d+ ?: FROM (\S+)(?: AS (\S+))?`)
)

// commandPrefix is how the runner echoes script commands: "\e[32;1m$ cmd\e[0;m".
const commandPrefix = "\x1b[32;1m$ "

type parser struct {
	job           *job
	stack         []*node // stack[0] is the root
	now           time.Time
	pendingHeader *node // section waiting for its header text
}

// detectLines is how many non-blank lines are checked for timestamps, so a
// log pasted together with some untimestamped text on top is still detected.
const detectLines = 20

func parse(r io.Reader) (*job, error) {
	// Logs are read whole: it keeps mode detection simple and there is no
	// line length limit (single lines of a job log can be huge).
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	log := string(data)

	root := &node{kind: kindRoot}
	p := &parser{job: &job{root: root, timestamped: hasTimestamps(log)}, stack: []*node{root}}

	for line := range strings.Lines(log) {
		p.line(strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r"))
	}

	// Close whatever is still open (truncated or cancelled jobs).
	for len(p.stack) > 1 {
		p.pop()
	}
	root.start, root.end = p.job.first, p.job.last

	return p.job, nil
}

// hasTimestamps reports whether any of the first non-blank lines of log has
// the FF_TIMESTAMPS prefix.
func hasTimestamps(log string) bool {
	checked := 0
	for line := range strings.Lines(log) {
		line = strings.TrimRight(line, "\r\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if tsLineRe.MatchString(line) {
			return true
		}
		if checked++; checked >= detectLines {
			return false
		}
	}
	return false
}

// line handles one physical line of the log file.
func (p *parser) line(s string) {
	content := s
	if p.job.timestamped {
		if m := tsLineRe.FindStringSubmatch(s); m != nil {
			if ts, err := time.Parse(time.RFC3339Nano, m[1]); err == nil {
				p.tick(ts)
			}
			if m[2] != "+" {
				p.pendingHeader = nil // new logical line
			}
			content = m[3]
		}
		// Lines without a timestamp prefix continue the previous chunk; they
		// come from "\r" that got turned into a newline (e.g. on copy/paste).
	} else {
		p.pendingHeader = nil
	}

	for seg := range strings.SplitSeq(content, "\r") {
		p.segment(seg)
	}
}

// tick advances the clock to ts. The clock never goes backwards, so a line
// that is out of order (batched output, clock skew) can't produce negative
// durations.
func (p *parser) tick(ts time.Time) {
	if ts.After(p.now) {
		p.now = ts
	}
	if p.job.first.IsZero() || ts.Before(p.job.first) {
		p.job.first = ts
	}
	if ts.After(p.job.last) {
		p.job.last = ts
	}
}

// segment handles a piece of a line delimited by "\r".
func (p *parser) segment(raw string) {
	text := ansiRe.ReplaceAllString(raw, "")

	rest := text
	if ms := markerRe.FindAllStringSubmatchIndex(text, -1); ms != nil {
		for _, m := range ms {
			name := text[m[6]:m[7]]
			if !p.job.timestamped {
				if sec, err := strconv.ParseInt(text[m[4]:m[5]], 10, 64); err == nil {
					p.tick(time.Unix(sec, 0).UTC())
				}
			}
			if text[m[2]:m[3]] == "start" {
				p.sectionStart(name)
			} else {
				p.sectionEnd(name)
			}
		}
		rest = text[ms[len(ms)-1][1]:]
	}

	rest = strings.TrimSpace(rest)
	if rest == "" {
		return
	}
	if p.pendingHeader != nil {
		p.pendingHeader.label = rest
		p.pendingHeader = nil
		return
	}

	p.metadata(rest)
	if !p.job.timestamped {
		return // can't time anything finer than sections
	}

	if after, ok := strings.CutPrefix(strings.TrimPrefix(raw, "\x1b[0K"), commandPrefix); ok {
		p.command(strings.TrimSpace(ansiRe.ReplaceAllString(after, "")))
		return
	}
	if p.inCommand() {
		if m := stepRe.FindStringSubmatch(rest); m != nil {
			p.buildStep(strings.TrimSpace(m[1]), m[2])
		}
	}
}

func (p *parser) metadata(s string) {
	switch {
	case strings.HasPrefix(s, "Running with gitlab-runner "):
		p.job.runner = strings.TrimPrefix(s, "Running with ")
	case p.job.image == "" && imageRe.MatchString(s):
		p.job.image = imageRe.FindStringSubmatch(s)[1]
	case s == "Job succeeded":
		p.job.status = "succeeded"
	case strings.HasPrefix(s, "ERROR: Job failed"):
		p.job.status = "failed: " + strings.TrimSpace(strings.TrimPrefix(s, "ERROR: Job failed:"))
	}
}

func (p *parser) top() *node { return p.stack[len(p.stack)-1] }

func (p *parser) push(n *node) {
	n.start = p.now
	n.parent = p.top()
	n.parent.children = append(n.parent.children, n)
	p.stack = append(p.stack, n)
}

func (p *parser) pop() {
	p.top().end = p.now
	p.stack = p.stack[:len(p.stack)-1]
}

// popTo closes stack entries until only the first n remain.
func (p *parser) popTo(n int) {
	for len(p.stack) > n {
		p.pop()
	}
}

func (p *parser) popWhile(k kind) {
	for len(p.stack) > 1 && p.top().kind == k {
		p.pop()
	}
}

func (p *parser) lastIndex(match func(*node) bool) int {
	for i := len(p.stack) - 1; i > 0; i-- {
		if match(p.stack[i]) {
			return i
		}
	}
	return -1
}

func (p *parser) inCommand() bool {
	return p.lastIndex(func(n *node) bool { return n.kind == kindCommand }) > 0
}

func (p *parser) sectionStart(name string) {
	n := &node{kind: kindSection, key: name}
	p.push(n)
	p.pendingHeader = n
}

func (p *parser) sectionEnd(name string) {
	p.pendingHeader = nil
	i := p.lastIndex(func(n *node) bool { return n.kind == kindSection && n.key == name })
	if i > 0 {
		p.popTo(i)
	}
}

// command starts a new script command, closing the previous one (and any
// sections, stages or steps it left open).
func (p *parser) command(cmd string) {
	if i := p.lastIndex(func(n *node) bool { return n.kind == kindCommand }); i > 0 {
		p.popTo(i)
	}
	p.push(&node{kind: kindCommand, label: "$ " + cmd})
}

// buildStep starts a container build step, optionally within a build stage
// identified by prefix (e.g. "[1/3]").
func (p *parser) buildStep(prefix, text string) {
	if strings.HasPrefix(text, "COMMIT") && p.top().kind != kindStep {
		return // a bare "COMMIT ..." line is only a step inside a build
	}

	p.popWhile(kindStep)
	if prefix != "" && (p.top().kind != kindStage || p.top().key != prefix) {
		p.popWhile(kindStage)
		name := prefix
		if m := fromRe.FindStringSubmatch(text); m != nil {
			name += " " + m[1] // base image, or the stage alias when present
			if m[2] != "" {
				name = prefix + " " + m[2]
			}
		}
		p.push(&node{kind: kindStage, key: prefix, label: name})
	}
	p.push(&node{kind: kindStep, label: text})
}

const (
	maxLabel = 110
	topN     = 5
)

type row struct {
	offset, dur, pct, label string
	color                   string
}

func render(w io.Writer, j *job, color bool) error {
	var b strings.Builder
	total := j.root.duration()

	field := func(name, value string) {
		if value != "" {
			fmt.Fprintf(&b, "%-8s %s\n", name+":", value)
		}
	}
	field("Status", j.status)
	field("Runner", j.runner)
	field("Image", j.image)
	field("Started", j.first.UTC().Format("2006-01-02 15:04:05 MST"))
	field("Total", fmtDur(total))
	if !j.timestamped {
		b.WriteString("\nnote: log has no per-line timestamps (enable FF_TIMESTAMPS), only section timing is available\n")
	}
	b.WriteByte('\n')

	pct := func(d time.Duration) float64 {
		if total <= 0 {
			return 0
		}
		return float64(d) / float64(total) * 100
	}
	mkRow := func(n *node, text string) row {
		d, pc := n.duration(), pct(n.duration())
		r := row{
			offset: fmtOffset(n.start.Sub(j.first)),
			dur:    fmtDur(d),
			pct:    fmt.Sprintf("%.1f%%", pc),
			label:  text,
		}
		if color {
			switch {
			case pc >= 25:
				r.color = term.Red
			case pc >= 10:
				r.color = term.Yellow
			}
		}
		return r
	}

	rows := []row{{offset: "OFFSET", dur: "DURATION", pct: "%", label: "NAME"}}
	var leaves []*node
	var walk func(n *node, depth int)
	walk = func(n *node, depth int) {
		for _, c := range n.children {
			rows = append(rows, mkRow(c, strings.Repeat("  ", depth)+truncate(label(c), maxLabel)))
			if len(c.children) == 0 {
				leaves = append(leaves, c)
			}
			walk(c, depth+1)
		}
	}
	walk(j.root, 0)
	writeRows(&b, rows)

	slices.SortStableFunc(leaves, func(a, c *node) int { return cmp.Compare(c.duration(), a.duration()) })
	leaves = leaves[:min(topN, len(leaves))]
	if len(leaves) > 0 {
		b.WriteString("\nSlowest:\n")
		top := []row{}
		for _, n := range leaves {
			text := label(n)
			if n.kind == kindStep && n.parent.kind == kindStage {
				text = n.parent.label + " " + text // steps are ambiguous without their stage
			}
			top = append(top, mkRow(n, truncate(text, maxLabel)))
		}
		writeRows(&b, top)
	}

	_, err := io.WriteString(w, b.String())
	return err
}

// writeRows writes rows as right-aligned numeric columns followed by the label.
func writeRows(b *strings.Builder, rows []row) {
	var wo, wd, wp int
	for _, r := range rows {
		wo = max(wo, term.VisibleWidth(r.offset))
		wd = max(wd, term.VisibleWidth(r.dur))
		wp = max(wp, term.VisibleWidth(r.pct))
	}
	for _, r := range rows {
		nums := term.Colorize(r.color, term.PadLeft(r.dur, wd)+"  "+term.PadLeft(r.pct, wp))
		fmt.Fprintf(b, "%s  %s  %s\n", term.PadLeft(r.offset, wo), nums, r.label)
	}
}

func label(n *node) string {
	if n.kind == kindSection {
		if n.label == "" {
			return n.key
		}
		return n.key + ": " + n.label
	}
	return n.label
}

func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

func fmtDur(d time.Duration) string {
	// Round before picking the unit, so 59.96s prints as 1m00s, not 60.0s.
	if d = d.Round(100 * time.Millisecond); d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	s := int(d.Round(time.Second).Seconds())
	if s < 3600 {
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh%02dm%02ds", s/3600, s/60%60, s%60)
}

func fmtOffset(d time.Duration) string {
	s := int(d.Truncate(time.Second).Seconds())
	if s >= 3600 {
		return fmt.Sprintf("+%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("+%d:%02d", s/60, s%60)
}

var errUsage = cli.Usage("glci <job-log-file | ->")

func main() {
	cli.Exit("glci", run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, term.ColorEnabled(os.Stdout)))
}

// run analyzes the log file named on the command line, or stdin when it is
// "-".
func run(args []string, stdin io.Reader, w, stderr io.Writer, color bool) error {
	name, err := parseArgs(args, stderr)
	if err != nil {
		return err
	}

	r := stdin
	if name != "-" {
		f, err := os.Open(name) // #nosec G304 G703 -- reading the user-selected log file is the point
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		r = f
	}

	j, err := parse(r)
	if err != nil {
		return err
	}
	if j.first.IsZero() {
		return errors.New("no timestamps or section markers found, is this a GitLab job log?")
	}

	return render(w, j, color)
}

// parseArgs returns the log file name from the command line, "-" for stdin.
// Flag errors and -h are reported to stderr by the flag package; a file
// name starting with "-" can be passed after "--".
func parseArgs(args []string, stderr io.Writer) (string, error) {
	flags := cli.FlagSet("glci", stderr, errUsage)
	if err := cli.Parse(flags, args); err != nil {
		return "", err
	}
	if flags.NArg() != 1 {
		return "", errUsage
	}
	return flags.Arg(0), nil
}
