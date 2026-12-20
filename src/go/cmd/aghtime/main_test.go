package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
)

// cet is the zone the tests run in, so they don't depend on the machine's.
var cet = time.FixedZone("CET", 3600)

// day is the test day, 00:00 local time. The fixture in testdata covers it.
var day = time.Date(2030, 1, 15, 0, 0, 0, 0, cet)

// at returns the time hh:mm:ss on day.
func at(hh, mm, ss int) time.Time {
	return day.Add(time.Duration(hh)*time.Hour + time.Duration(mm)*time.Minute + time.Duration(ss)*time.Second)
}

// logLine returns a query log line like AdGuard Home writes, with an answer
// and a filtering result, for a query of ip for host at t.
func logLine(t time.Time, ip, host string) string {
	return fmt.Sprintf(`{"T":%q,"QH":%q,"QT":"A","QC":"IN","CP":"",`+
		`"Answer":"AAGBgAABAAEAAAAA","IP":%q,"Result":{"Rules":[{"Text":"||ads.example^","FilterListID":1}],"Reason":3,"IsFiltered":true},`+
		`"Elapsed":1534917,"Upstream":"https://dns.example:443/dns-query"}`,
		t.UTC().Format(time.RFC3339Nano), host, ip)
}

// writeLog writes lines to the file name in dir.
func writeLog(t *testing.T, dir, name string, lines ...string) {
	t.Helper()
	data := strings.Join(lines, "\n")
	if len(lines) > 0 {
		data += "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestParseArgs(t *testing.T) {
	ip := netip.MustParseAddr("192.168.1.62")
	for _, tt := range []struct {
		args []string
		want config
	}{
		{[]string{"192.168.1.62"}, config{path: "querylog.json", ip: ip}},
		{[]string{"192.168.1.62", "3"}, config{path: "querylog.json", ip: ip, daysAgo: 3}},
		{[]string{"log.json", "192.168.1.62"}, config{path: "log.json", ip: ip}},
		{[]string{"log.json", "192.168.1.62", "1"}, config{path: "log.json", ip: ip, daysAgo: 1}},
		// A file named like an IP address needs days-ago to be read as a file.
		{[]string{"10.0.0.1", "192.168.1.62", "0"}, config{path: "10.0.0.1", ip: ip}},
		{[]string{"::ffff:192.168.1.62"}, config{path: "querylog.json", ip: ip}},
		{[]string{"fe80::1%en0"}, config{path: "querylog.json", ip: netip.MustParseAddr("fe80::1")}},
		{[]string{"-gap", "5m", "-min-active", "1", "192.168.1.62"},
			config{path: "querylog.json", ip: ip, gap: 5 * time.Minute, minActive: 1}},
	} {
		if tt.want.gap == 0 {
			tt.want.gap, tt.want.minActive = 10*time.Minute, 3
		}
		got, err := parseArgs(tt.args, io.Discard)
		if err != nil || got != tt.want {
			t.Errorf("parseArgs(%q) = %+v, %v; want %+v", tt.args, got, err, tt.want)
		}
	}

	for _, args := range [][]string{
		{},
		{"a", "b", "c", "d"},
		{"nope"},
		{"log.json", "nope"},
		{"192.168.1.62", "-1"},
		{"192.168.1.62", "x"},
		{"192.168.1.62", "10.0.0.1"},
		{"-gap", "30s", "192.168.1.62"},
		{"-min-active", "0", "192.168.1.62"},
	} {
		if _, err := parseArgs(args, io.Discard); !errors.Is(err, cli.ErrUsage) {
			t.Errorf("parseArgs(%q) = %v, want a usage error", args, err)
		}
	}
	if _, err := parseArgs([]string{"-gap", "soon", "192.168.1.62"}, io.Discard); !errors.Is(err, cli.ErrFlags) {
		t.Errorf("bad flag value: got %v, want ErrFlags", err)
	}
	if _, err := parseArgs([]string{"-h"}, io.Discard); !errors.Is(err, flag.ErrHelp) {
		t.Errorf("-h: got %v, want flag.ErrHelp", err)
	}
}

func TestBackgroundHost(t *testing.T) {
	for _, host := range []string{
		"connectivitycheck.gstatic.com",
		"connectivitycheck.android.com",
		"captive.apple.com",
		"www.msftconnecttest.com",
		"time.apple.com",
		"time-ios.apple.com",
		"time.euro.apple.com",
		"time.android.com",
		"pool.ntp.org",
		"2.android.pool.ntp.org",
		"1-courier.push.apple.com",
		"mtalk.google.com",
		"alt3-mtalk.google.com",
		"62.1.168.192.in-addr.arpa",
		"b.a.9.8.ip6.arpa",
		"printer.local",
		"MTALK.Google.com.", // case and a trailing dot
	} {
		if !backgroundHost.MatchString(host) {
			t.Errorf("%s: not background, want background", host)
		}
	}
	for _, host := range []string{
		"www.youtube.com",
		"rr1---sn-abc.googlevideo.com",
		"apple.com",
		"time.com",
		"mytime.google.com",
		"notmtalk.google.com",
		"push.apple.com.evil.example",
		"local.example",
		"localhost",
	} {
		if backgroundHost.MatchString(host) {
			t.Errorf("%s: background, want not background", host)
		}
	}
}

// queriesAt returns one query for host at each of the given minutes of
// day, mm after hh:00.
func queriesAt(host string, hh int, minutes ...int) []query {
	var qs []query
	for _, mm := range minutes {
		qs = append(qs, query{t: at(hh, mm, 20), host: host})
	}
	return qs
}

func TestEstimate(t *testing.T) {
	type span struct{ start, end string } // as "15:04"
	for _, tt := range []struct {
		name      string
		queries   []query
		gap       time.Duration
		minActive int
		want      []span
		counts    []int
	}{
		{name: "no queries", gap: 10 * time.Minute, minActive: 3},
		{
			name: "minutes at most gap apart join, the end is a minute past the last",
			// 08:00 to 08:10 is exactly gap, 08:10 to 08:21 one minute more.
			queries: queriesAt("a.example", 8, 0, 1, 10, 21, 22, 23),
			gap:     10 * time.Minute, minActive: 3,
			want:   []span{{"08:00", "08:11"}, {"08:21", "08:24"}},
			counts: []int{3, 3},
		},
		{
			name:    "a smaller gap splits them",
			queries: queriesAt("a.example", 8, 0, 1, 2, 10, 11, 12),
			gap:     5 * time.Minute, minActive: 3,
			want:   []span{{"08:00", "08:03"}, {"08:10", "08:13"}},
			counts: []int{3, 3},
		},
		{
			name: "min-active counts minutes, not queries",
			queries: append(append(queriesAt("a.example", 9, 0, 0, 0, 0, 1, 1, 1),
				queriesAt("b.example", 9, 30, 31, 32)...), queriesAt("c.example", 9, 32)...),
			gap: 10 * time.Minute, minActive: 3,
			want:   []span{{"09:30", "09:33"}},
			counts: []int{4},
		},
		{
			name: "background queries neither count nor join sessions",
			queries: append(queriesAt("mtalk.google.com", 10, 0, 5, 10, 15, 20, 25, 30, 35),
				queriesAt("a.example", 10, 1, 2, 3, 22, 23, 24)...),
			gap: 10 * time.Minute, minActive: 3,
			want:   []span{{"10:01", "10:04"}, {"10:22", "10:25"}},
			counts: []int{3, 3},
		},
		{
			name: "out of order, as across a rotation",
			queries: append(queriesAt("a.example", 11, 7, 8, 9),
				queriesAt("a.example", 11, 0, 1, 2)...),
			gap: 10 * time.Minute, minActive: 3,
			want:   []span{{"11:00", "11:10"}},
			counts: []int{6},
		},
		{
			name:    "min-active 1 keeps lone minutes",
			queries: queriesAt("a.example", 12, 0, 30),
			gap:     10 * time.Minute, minActive: 1,
			want:   []span{{"12:00", "12:01"}, {"12:30", "12:31"}},
			counts: []int{1, 1},
		},
		{
			name:    "a session that's too short at the end is dropped too",
			queries: queriesAt("a.example", 13, 0, 1, 2, 30, 31),
			gap:     10 * time.Minute, minActive: 3,
			want:   []span{{"13:00", "13:03"}},
			counts: []int{3},
		},
	} {
		got := estimate(tt.queries, tt.gap, tt.minActive)
		var spans []span
		var counts []int
		for _, s := range got {
			spans = append(spans, span{s.start.In(cet).Format("15:04"), s.end.In(cet).Format("15:04")})
			counts = append(counts, s.queries)
		}
		if fmt.Sprint(spans) != fmt.Sprint(tt.want) || fmt.Sprint(counts) != fmt.Sprint(tt.counts) {
			t.Errorf("%s: got %v %v, want %v %v", tt.name, spans, counts, tt.want, tt.counts)
		}
	}
}

func TestScanLogs(t *testing.T) {
	ip := netip.MustParseAddr("10.0.0.62")
	start, end := day, day.AddDate(0, 0, 1)
	dir := t.TempDir()
	path := filepath.Join(dir, "querylog.json")
	writeLog(t, dir, "querylog.json.1",
		logLine(at(-2, 0, 0), "10.0.0.6", "first.example"),
		logLine(at(-1, 0, 0), "10.0.0.62", "yesterday.example"),
		logLine(at(0, 0, 0), "10.0.0.62", "midnight.example"),
		logLine(at(8, 0, 0), "10.0.0.6", "prefix.example"),
		logLine(at(8, 1, 0), "10.0.0.162", "suffix.example"),
		logLine(at(8, 2, 0), "10.0.0.62", "rotated.example"),
	)
	writeLog(t, dir, "querylog.json",
		"",
		`{"T":"2030-01-15T09:00:00Z","QH":"cut.example","IP":"10.0.0.62"`, // being written
		`{"T":"2030-01-15T09:00:00Z","QH":"other.example","IP":"10.0.0.6"`,
		logLine(at(9, 1, 0), "10.0.0.62", "current.example"),
		logLine(at(9, 2, 0), "10.0.0.62", "")+"  \r",
		logLine(at(23, 59, 59), "10.0.0.62", "late.example"),
		logLine(at(24, 0, 0), "10.0.0.62", "tomorrow.example"),
	)

	scan, err := scanLogs(path, ip, start, end)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, q := range scan.queries {
		got = append(got, q.t.In(cet).Format("15:04 ")+q.host)
	}
	want := []string{"00:00 midnight.example", "08:02 rotated.example", "09:01 current.example", "09:02 ", "23:59 late.example"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("queries = %q, want %q", got, want)
	}
	if !scan.first.Equal(at(-2, 0, 0)) {
		t.Errorf("first = %v, want the oldest entry of the rotated log, %v", scan.first, at(-2, 0, 0))
	}
	if scan.malformed != 1 {
		t.Errorf("malformed = %d, want 1 (lines of other clients aren't decoded)", scan.malformed)
	}

	// Without the rotated log, and with only the rotated log.
	if err := os.Rename(path+".1", filepath.Join(dir, "old")); err != nil {
		t.Fatal(err)
	}
	if scan, err := scanLogs(path, ip, start, end); err != nil || len(scan.queries) != 3 {
		t.Errorf("without querylog.json.1: %d queries, %v; want 3", len(scan.queries), err)
	}
	if err := os.Rename(filepath.Join(dir, "old"), path+".1"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if scan, err := scanLogs(path, ip, start, end); err != nil || len(scan.queries) != 2 {
		t.Errorf("only querylog.json.1: %d queries, %v; want 2", len(scan.queries), err)
	}
	if _, err := scanLogs(filepath.Join(dir, "missing.json"), ip, start, end); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no log at all: got %v, want ErrNotExist", err)
	}
}

func TestScanLogsIPv6AndLongLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "querylog.json")
	long := logLine(at(8, 0, 0), "fd00::1", "long.example")
	long = strings.Replace(long, `"AAGBgAABAAEAAAAA"`, `"`+strings.Repeat("A", 200_000)+`"`, 1)
	writeLog(t, dir, "querylog.json",
		long,
		logLine(at(8, 1, 0), "fd00::1", "short.example"),
		logLine(at(8, 2, 0), "fd00::10", "other.example"),
	)
	scan, err := scanLogs(path, netip.MustParseAddr("fd00:0:0::1"), day, day.AddDate(0, 0, 1))
	if err != nil || len(scan.queries) != 2 {
		t.Errorf("got %d queries, %v; want 2", len(scan.queries), err)
	}
}

func TestReport(t *testing.T) {
	ip := netip.MustParseAddr("10.0.0.62")
	sessions := []session{
		{start: at(8, 30, 0), end: at(8, 56, 0), queries: 1},
		{start: at(14, 25, 0), end: at(16, 20, 0), queries: 812},
	}
	want := "10.0.0.62 on Tue 15 Jan 2030: 2h 21m\n" +
		"  08:30 - 08:56     26m  1 query\n" +
		"  14:25 - 16:20  1h 55m  812 queries\n"
	if got := report(ip, day, 813, sessions); got != want {
		t.Errorf("report:\n%s\nwant:\n%s", got, want)
	}
	if got, want := report(ip, day, 0, nil), "10.0.0.62 on Tue 15 Jan 2030: no queries\n"; got != want {
		t.Errorf("report = %q, want %q", got, want)
	}
	if got, want := report(ip, day, 1, nil), "10.0.0.62 on Tue 15 Jan 2030: no activity (1 background query)\n"; got != want {
		t.Errorf("report = %q, want %q", got, want)
	}

	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{0, "0m"}, {29 * time.Second, "0m"}, {59 * time.Minute, "59m"},
		{time.Hour, "1h 0m"}, {3*time.Hour + 35*time.Minute, "3h 35m"}, {25 * time.Hour, "25h 0m"},
	} {
		if got := formatDuration(tt.d); got != tt.want {
			t.Errorf("formatDuration(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}

// TestRunFixture runs the command on testdata, a little over a day of a real
// query log, anonymized: made-up client IPs and names (h<n>.example),
// background names replaced by generic ones and times shifted by whole
// minutes. 10.0.0.62 is the device; 10.0.0.6 and 10.0.0.162 are other
// clients, sampled. The log was rotated at 02:47, so the first session of
// the day is in querylog.json.1. The expected output is what the estimate
// gave the day it was written, so a change shows up here as a different
// total and sessions.
func TestRunFixture(t *testing.T) {
	t.Chdir("testdata")
	now := at(22, 0, 0)
	const before = "aghtime: the log starts at Mon 14 Jan 22:44, earlier activity isn't in it\n"
	for _, tt := range []struct {
		args         []string
		want, stderr string
	}{
		{
			args: []string{"10.0.0.62"},
			want: "10.0.0.62 on Tue 15 Jan 2030: 7h 6m\n" +
				"  01:45 - 01:48      3m  26 queries\n" +
				"  05:47 - 05:52      5m  26 queries\n" +
				"  07:45 - 10:38  2h 53m  400 queries\n" +
				"  10:52 - 11:12     20m  16 queries\n" +
				"  11:22 - 12:38  1h 16m  42 queries\n" +
				"  12:49 - 12:54      5m  6 queries\n" +
				"  13:04 - 13:40     36m  12 queries\n" +
				"  13:50 - 14:10     20m  24 queries\n" +
				"  14:25 - 14:46     21m  6 queries\n" +
				"  17:45 - 18:16     31m  21 queries\n" +
				"  21:00 - 21:06      6m  4 queries\n" +
				"  21:35 - 21:54     19m  57 queries\n" +
				"  22:05 - 22:16     11m  19 queries\n",
		},
		{
			args: []string{"-gap", "5m", "-min-active", "4", "querylog.json", "10.0.0.62"},
			want: "10.0.0.62 on Tue 15 Jan 2030: 3h 42m\n" +
				"  07:52 - 10:13  2h 21m  382 queries\n" +
				"  10:34 - 10:38      4m  8 queries\n" +
				"  11:02 - 11:12     10m  9 queries\n" +
				"  11:45 - 11:54      9m  10 queries\n" +
				"  12:00 - 12:14     14m  15 queries\n" +
				"  13:04 - 13:12      8m  4 queries\n" +
				"  13:34 - 13:40      6m  4 queries\n" +
				"  13:59 - 14:10     11m  18 queries\n" +
				"  21:35 - 21:54     19m  57 queries\n",
		},
		{
			args:   []string{"10.0.0.62", "1"},
			want:   "10.0.0.62 on Mon 14 Jan 2030: no activity (30 background queries)\n",
			stderr: before,
		},
		{
			args:   []string{"10.0.0.62", "2"},
			want:   "10.0.0.62 on Sun 13 Jan 2030: no queries\n",
			stderr: before,
		},
		{
			// Only the start of 10.0.0.162's address.
			args: []string{"10.0.0.16"},
			want: "10.0.0.16 on Tue 15 Jan 2030: no queries\n",
		},
	} {
		var w, stderr strings.Builder
		if err := run(tt.args, &w, &stderr, now); err != nil {
			t.Errorf("run(%q): %v", tt.args, err)
			continue
		}
		if w.String() != tt.want || stderr.String() != tt.stderr {
			t.Errorf("run(%q):\n%s(stderr %q)\nwant:\n%s(stderr %q)", tt.args, w.String(), stderr.String(), tt.want, tt.stderr)
		}
	}
}

func TestRunErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := run([]string{"10.0.0.62"}, io.Discard, io.Discard, day); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no log: got %v, want ErrNotExist", err)
	}
	writeLog(t, ".", "querylog.json")
	var w, stderr strings.Builder
	if err := run([]string{"10.0.0.62"}, &w, &stderr, day); err != nil {
		t.Fatal(err)
	}
	if got, want := stderr.String(), "aghtime: querylog.json has no entries\n"; got != want {
		t.Errorf("empty log: stderr = %q, want %q", got, want)
	}
	writeLog(t, ".", "querylog.json", `{"IP":"10.0.0.62",`)
	stderr.Reset()
	if err := run([]string{"10.0.0.62"}, io.Discard, &stderr, day); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "skipped 1 malformed line(s)") {
		t.Errorf("malformed log: stderr = %q, want it to report the line", stderr.String())
	}
}
