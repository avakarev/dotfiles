// Command aghtime estimates how long a device was in use on a given day
// from the DNS queries it made, as recorded in an AdGuard Home query log. It
// is meant for keeping an eye on a kid's device as part of parental control.
//
// Usage:
//
//	aghtime [-gap duration] [-min-active n] [file] ip [days-ago]
//
// file is the query log, querylog.json in the current directory by default.
// file.1, the previous log AdGuard Home rotates it to, is read too when it
// exists. ip is the device's address, e.g. 192.168.1.62. days-ago picks the
// day, in local time: 0 (the default) is today, 1 yesterday and so on.
//
// It prints the estimated total and the sessions it's made of:
//
//	192.168.1.62 on Sat 19 Dec 2026: 2h 21m
//	  08:30 - 08:56     26m  143 queries
//	  14:25 - 16:20  1h 55m  812 queries
//
// The estimate works on minutes: each minute in which the device sent a
// query is an active minute. Active minutes at most -gap apart (10m by
// default) join into one session, which runs from its first active minute
// to the end of its last, so short pauses (reading, a video playing from
// names the device has cached) count as use. Sessions with fewer than
// -min-active active minutes (3 by default) are dropped as the background
// traffic of an idle device: push, sync, app refresh. Queries for names that
// devices look up on a timer whether or not they're in use (connectivity
// checks, time servers, push channels, reverse and .local lookups) are left
// out altogether.
//
// It's an estimate, not a measurement: DNS shows when a device talks to the
// internet, not when its screen is on. AdGuard Home keeps the newest queries
// in memory before writing them to the file, so the last few minutes may be
// missing, and with client IP anonymization turned on there's nothing to
// match the address against.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
	"github.com/avakarev/dotfiles/src/go/internal/term"
)

const defaultFile = "querylog.json"

// maxLine is the longest log line read. Entries hold a base64 DNS answer
// and the original one, each at most 64 KiB before encoding.
const maxLine = 1 << 20

// backgroundHost matches names devices look up on a timer whether or not
// anyone is using them, which say nothing about use.
var backgroundHost = regexp.MustCompile(`(?i)(^|\.)(` +
	// Connectivity and captive portal checks.
	`connectivitycheck\.(gstatic|android)\.com|clients3\.google\.com|captive\.apple\.com|` +
	`msftconnecttest\.com|msftncsi\.com|detectportal\.firefox\.com|nmcheck\.gnome\.org|` +
	// Time servers.
	`time(-ios|-macos)?\.(euro\.)?apple\.com|time\.(android|google|windows)\.com|ntp\.org|` +
	// Push notification channels.
	`push\.apple\.com|(alt\d+-)?mtalk\d*\.google\.com|` +
	// Reverse and local network lookups.
	`in-addr\.arpa|ip6\.arpa|local` +
	`)\.?$`)

var errUsage = cli.Usage("aghtime [-gap duration] [-min-active n] [file] ip [days-ago]")

// config is what the command line asks for.
type config struct {
	path      string     // the query log
	ip        netip.Addr // the device
	daysAgo   int        // 0 is today
	gap       time.Duration
	minActive int
}

// entry holds the fields of a query log entry that are used.
type entry struct {
	T  time.Time `json:"T"`  // when the query was made
	QH string    `json:"QH"` // the name looked up
	IP string    `json:"IP"` // the client
}

// query is a DNS query the device made.
type query struct {
	t    time.Time
	host string
}

// logScan is what scanLogs found in the query log.
type logScan struct {
	queries   []query   // the device's queries on the day, in log order
	first     time.Time // the time of the oldest entry, zero if there's none
	malformed int       // lines that aren't a log entry
}

// session is a stretch of time the device was in use.
type session struct {
	start, end time.Time
	queries    int
}

func main() {
	cli.Exit("aghtime", run(os.Args[1:], os.Stdout, os.Stderr, time.Now()))
}

func run(args []string, w, stderr io.Writer, now time.Time) error {
	cfg, err := parseArgs(args, stderr)
	if err != nil {
		return err
	}
	start := time.Date(now.Year(), now.Month(), now.Day()-cfg.daysAgo, 0, 0, 0, 0, now.Location())
	end := start.AddDate(0, 0, 1)

	scan, err := scanLogs(cfg.path, cfg.ip, start, end)
	if err != nil {
		return err
	}
	if scan.malformed > 0 {
		_, _ = fmt.Fprintf(stderr, "aghtime: skipped %d malformed line(s)\n", scan.malformed)
	}
	if scan.first.IsZero() {
		_, _ = fmt.Fprintf(stderr, "aghtime: %s has no entries\n", cfg.path)
	} else if scan.first.After(start) {
		_, _ = fmt.Fprintf(stderr, "aghtime: the log starts at %s, earlier activity isn't in it\n",
			scan.first.In(now.Location()).Format("Mon 2 Jan 15:04"))
	}

	sessions := estimate(scan.queries, cfg.gap, cfg.minActive)
	_, err = io.WriteString(w, report(cfg.ip, start, len(scan.queries), sessions))
	return err
}

// parseArgs reads the command line: flags, then [file] ip [days-ago]. The
// file is optional even though it comes first, so with two arguments the
// first is the file unless it's an IP address. Flag errors and -h are
// reported to stderr by the flag package.
func parseArgs(args []string, stderr io.Writer) (config, error) {
	cfg := config{path: defaultFile}
	flags := cli.FlagSet("aghtime", stderr, errUsage)
	flags.DurationVar(&cfg.gap, "gap", 10*time.Minute,
		"longest time from one minute with queries to the next that still joins them into one session")
	flags.IntVar(&cfg.minActive, "min-active", 3,
		"fewest minutes with queries a session needs, shorter ones are background traffic")
	if err := cli.Parse(flags, args); err != nil {
		return cfg, err
	}
	rest := flags.Args()
	if len(rest) == 0 || len(rest) > 3 {
		return cfg, errUsage
	}
	if _, err := netip.ParseAddr(rest[0]); len(rest) == 3 || (len(rest) == 2 && err != nil) {
		cfg.path, rest = rest[0], rest[1:]
	}
	ip, err := netip.ParseAddr(rest[0])
	if err != nil {
		return cfg, fmt.Errorf("invalid IP address %q\n%w", rest[0], errUsage)
	}
	// The log has neither zones (fe80::1%en0) nor IPv4-mapped IPv6 addresses.
	cfg.ip = ip.WithZone("").Unmap()
	if len(rest) == 2 {
		n, err := strconv.Atoi(rest[1])
		if err != nil || n < 0 {
			return cfg, fmt.Errorf("invalid days-ago %q: want 0 (today), 1 (yesterday) and so on\n%w", rest[1], errUsage)
		}
		cfg.daysAgo = n
	}
	if cfg.gap < time.Minute {
		return cfg, fmt.Errorf("invalid -gap %v: want 1m or more\n%w", cfg.gap, errUsage)
	}
	if cfg.minActive < 1 {
		return cfg, fmt.Errorf("invalid -min-active %d: want 1 or more\n%w", cfg.minActive, errUsage)
	}
	return cfg, nil
}

// scanLogs reads the queries ip made in [start, end) from the query log at
// path and, before it, from path.1, the older log AdGuard Home rotates it
// to, if there is one. Either may be missing (path is, briefly, right after
// a rotation), but not both.
func scanLogs(path string, ip netip.Addr, start, end time.Time) (logScan, error) {
	var scan logScan
	found := false
	for _, p := range []string{path + ".1", path} {
		f, err := os.Open(p) // #nosec G304 -- reading the log named on the command line is the point
		if errors.Is(err, fs.ErrNotExist) && (p != path || found) {
			continue
		}
		if err != nil {
			return scan, err
		}
		found = true
		err = scan.read(f, ip, start, end)
		_ = f.Close()
		if err != nil {
			return scan, fmt.Errorf("reading %s: %w", p, err)
		}
	}
	return scan, nil
}

// read adds the queries ip made in [start, end) from the log in r. Only
// lines that contain the address are decoded, which keeps big logs fast.
func (s *logScan) read(r io.Reader, ip netip.Addr, start, end time.Time) error {
	needle := []byte(`"` + ip.String() + `"`)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if s.first.IsZero() {
			var e entry
			if json.Unmarshal(line, &e) == nil {
				s.first = e.T
			}
		}
		if !bytes.Contains(line, needle) {
			continue
		}
		var e entry
		if err := json.Unmarshal(line, &e); err != nil {
			s.malformed++
			continue
		}
		addr, err := netip.ParseAddr(e.IP)
		if err != nil || addr.Unmap() != ip || e.T.Before(start) || !e.T.Before(end) {
			continue
		}
		s.queries = append(s.queries, query{t: e.T, host: e.QH})
	}
	return sc.Err()
}

// estimate turns queries into sessions of use, as described in the package
// comment: active minutes at most gap apart form a session, and sessions
// with fewer than minActive active minutes are dropped. Queries for
// background names don't count.
func estimate(queries []query, gap time.Duration, minActive int) []session {
	var minutes []time.Time
	for _, q := range queries {
		if !backgroundHost.MatchString(q.host) {
			minutes = append(minutes, q.t.Truncate(time.Minute))
		}
	}
	slices.SortFunc(minutes, time.Time.Compare)

	var sessions []session
	var cur session
	active := 0 // active minutes in cur
	for _, m := range minutes {
		last := cur.end.Add(-time.Minute) // the last active minute of cur
		switch {
		case active > 0 && m.Equal(last):
		case active > 0 && m.Sub(last) <= gap:
			active++
		default:
			if active >= minActive {
				sessions = append(sessions, cur)
			}
			cur, active = session{start: m}, 1
		}
		cur.end = m.Add(time.Minute)
		cur.queries++
	}
	if active >= minActive {
		sessions = append(sessions, cur)
	}
	return sessions
}

// report formats the total and the sessions of ip on day. queries is the
// number of queries the device made that day, to tell "nothing in the log"
// from "nothing that looks like use".
func report(ip netip.Addr, day time.Time, queries int, sessions []session) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s on %s: ", ip, day.Format("Mon 2 Jan 2006"))
	if len(sessions) == 0 {
		if queries == 0 {
			b.WriteString("no queries\n")
		} else {
			fmt.Fprintf(&b, "no activity (%s)\n", plural(queries, "background query", "background queries"))
		}
		return b.String()
	}

	var total time.Duration
	width := 0
	for _, s := range sessions {
		total += s.end.Sub(s.start)
		width = max(width, len(formatDuration(s.end.Sub(s.start))))
	}
	b.WriteString(formatDuration(total) + "\n")
	for _, s := range sessions {
		fmt.Fprintf(&b, "  %s - %s  %s  %s\n",
			s.start.In(day.Location()).Format("15:04"), s.end.In(day.Location()).Format("15:04"),
			term.PadLeft(formatDuration(s.end.Sub(s.start)), width), plural(s.queries, "query", "queries"))
	}
	return b.String()
}

// plural returns n followed by one or many, whichever fits n.
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// formatDuration formats d in whole minutes, e.g. "26m" or "3h 35m".
func formatDuration(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dh %dm", m/60, m%60)
}
