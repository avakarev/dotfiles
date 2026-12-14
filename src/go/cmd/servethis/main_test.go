package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseArgs(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want config
	}{
		{nil, config{host: defaultHost, port: defaultPort, open: true}},
		{[]string{"3000"}, config{host: defaultHost, port: 3000, open: true}},
		{[]string{"0"}, config{host: defaultHost, port: 0, open: true}},
		{[]string{"-host", "127.0.0.1", "-no-open", "9000"}, config{host: "127.0.0.1", port: 9000, open: false}},
	} {
		got, err := parseArgs(tt.args, io.Discard)
		if err != nil {
			t.Errorf("parseArgs(%q): %v", tt.args, err)
			continue
		}
		if got != tt.want {
			t.Errorf("parseArgs(%q) = %+v, want %+v", tt.args, got, tt.want)
		}
	}

	for _, tt := range []struct {
		args []string
		want error
	}{
		{[]string{"x"}, errUsage},
		{[]string{"65536"}, errUsage},
		{[]string{"80", "81"}, errUsage},
		{[]string{"-bogus"}, errFlags},
		{[]string{"-1"}, errFlags}, // parsed as a flag
		{[]string{"-h"}, flag.ErrHelp},
	} {
		if _, err := parseArgs(tt.args, io.Discard); !errors.Is(err, tt.want) {
			t.Errorf("parseArgs(%q): err = %v, want %v", tt.args, err, tt.want)
		}
	}
}

func TestServerURLs(t *testing.T) {
	ips := []net.IP{
		net.ParseIP("192.168.1.10"),
		net.ParseIP("127.0.0.1"),
		net.ParseIP("169.254.3.4"), // link-local
		net.ParseIP("10.0.0.5"),
		net.ParseIP("fe80::1"),     // IPv6
		net.ParseIP("2001:db8::1"), // IPv6
		net.ParseIP("127.0.0.1"),   // listed twice (several loopback interfaces)
		net.ParseIP("192.168.1.10"),
	}
	all := []string{"http://127.0.0.1:8080/", "http://192.168.1.10:8080/", "http://10.0.0.5:8080/"}

	for _, tt := range []struct {
		host string
		ips  []net.IP
		want []string
	}{
		{"127.0.0.1", ips, []string{"http://127.0.0.1:8080/"}},
		{"localhost", ips, []string{"http://localhost:8080/"}},
		{"192.168.1.10", ips, []string{"http://192.168.1.10:8080/"}},
		{"::1", ips, []string{"http://[::1]:8080/"}},
		{"0.0.0.0", ips, all},
		{"::", ips, all},
		{"", ips, all},
		{"0.0.0.0", nil, []string{"http://localhost:8080/"}},
	} {
		if got := serverURLs(tt.host, 8080, tt.ips); !slices.Equal(got, tt.want) {
			t.Errorf("serverURLs(%q) = %q, want %q", tt.host, got, tt.want)
		}
	}
}

func TestLocalIPv4s(t *testing.T) {
	ips := localIPv4s()
	for _, ip := range ips {
		if ip.To4() == nil {
			t.Errorf("localIPv4s returned non-IPv4 %v", ip)
		}
	}
	if !slices.ContainsFunc(ips, net.IP.IsLoopback) {
		t.Logf("no loopback address found in %v", ips) // unusual, but not this code's fault
	}
}

func TestTildePath(t *testing.T) {
	sep := string(filepath.Separator)
	home := sep + filepath.Join("home", "me")
	for _, tt := range []struct{ path, home, want string }{
		{filepath.Join(home, "src", "site"), home, "~" + sep + filepath.Join("src", "site")},
		{home, home, "~"},
		{home + "2", home, home + "2"}, // only whole path components
		{sep + "srv", home, sep + "srv"},
		{filepath.Join(home, "x"), "", filepath.Join(home, "x")},
		{sep + "x", sep, sep + "x"},
	} {
		if got := tildePath(tt.path, tt.home); got != tt.want {
			t.Errorf("tildePath(%q, %q) = %q, want %q", tt.path, tt.home, got, tt.want)
		}
	}
}

func TestOpenCommand(t *testing.T) {
	const url = "http://localhost:8080/"
	env := func(vars map[string]string) func(string) string {
		return func(k string) string { return vars[k] }
	}
	found := func(string) (string, error) { return "/usr/bin/xdg-open", nil }
	missing := func(string) (string, error) { return "", errors.New("not found") }

	for _, tt := range []struct {
		name     string
		goos     string
		env      map[string]string
		lookPath func(string) (string, error)
		want     []string
	}{
		{"macOS", "darwin", nil, missing, []string{"open", url}},
		{"Linux X11", "linux", map[string]string{"DISPLAY": ":0"}, found, []string{"xdg-open", url}},
		{"Linux Wayland", "linux", map[string]string{"WAYLAND_DISPLAY": "wayland-0"}, found, []string{"xdg-open", url}},
		{"headless Linux", "linux", nil, found, nil},
		{"Linux without xdg-open", "linux", map[string]string{"DISPLAY": ":0"}, missing, nil},
		{"Windows", "windows", nil, found, nil},
	} {
		if got := openCommand(tt.goos, env(tt.env), tt.lookPath, url); !slices.Equal(got, tt.want) {
			t.Errorf("%s: openCommand = %q, want %q", tt.name, got, tt.want)
		}
	}
}

// syncBuffer is a log destination that is safe to read while the server
// writes to it.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestServe(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.txt")
	writeFile(t, outside, "secret")

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "hello.txt"), "hello")
	writeFile(t, filepath.Join(dir, "sub", "page.html"), "<p>page</p>")
	if err := os.Symlink(outside, filepath.Join(dir, "escape.txt")); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var logs syncBuffer
	ports := make(chan int, 1)
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, config{host: "127.0.0.1", port: 0, dir: dir}, &logs, func(p int) { ports <- p })
	}()

	var base string
	select {
	case p := <-ports:
		base = serverURLs("127.0.0.1", p, nil)[0]
	case err := <-done:
		t.Fatalf("serve returned early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("server didn't start")
	}

	get := func(path string) (int, string, http.Header) {
		t.Helper()
		resp, err := http.Get(base + strings.TrimPrefix(path, "/")) // #nosec G107 -- local test server
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body), resp.Header
	}

	if status, body, header := get("/hello.txt"); status != http.StatusOK || body != "hello" {
		t.Errorf("GET /hello.txt = %d %q, want 200 \"hello\"", status, body)
	} else if cc := header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	if status, body, _ := get("/"); status != http.StatusOK || !strings.Contains(body, "hello.txt") || !strings.Contains(body, "sub/") {
		t.Errorf("GET / = %d, want a listing with hello.txt and sub/:\n%s", status, body)
	}
	if status, body, _ := get("/sub/page.html"); status != http.StatusOK || body != "<p>page</p>" {
		t.Errorf("GET /sub/page.html = %d %q", status, body)
	}
	if status, _, _ := get("/missing"); status != http.StatusNotFound {
		t.Errorf("GET /missing = %d, want 404", status)
	}
	if status, body, _ := get("/escape.txt"); status == http.StatusOK || strings.Contains(body, "secret") {
		t.Errorf("GET /escape.txt = %d %q, symlinks out of the directory must not be served", status, body)
	}
	if status, body, _ := get("/../" + filepath.Base(outside)); status == http.StatusOK || strings.Contains(body, "secret") {
		t.Errorf("GET /../ = %d %q, must not leave the directory", status, body)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve after cancel: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("server didn't shut down")
	}

	for _, want := range []string{"GET /hello.txt 200", "GET /missing 404"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log is missing %q:\n%s", want, logs.String())
		}
	}
}

// readerFromWriter is a ResponseWriter that, like net/http's, implements
// io.ReaderFrom, and records whether it was used.
type readerFromWriter struct {
	*httptest.ResponseRecorder
	used bool
}

func (w *readerFromWriter) ReadFrom(src io.Reader) (int64, error) {
	w.used = true
	return io.Copy(w.ResponseRecorder, src)
}

func TestStatusRecorderReadFrom(t *testing.T) {
	// io.CopyN, as used by the file server, wraps the file in a LimitedReader.
	copyN := func(w io.Writer) {
		t.Helper()
		if _, err := io.CopyN(w, strings.NewReader("hello"), 5); err != nil {
			t.Fatal(err)
		}
	}

	inner := &readerFromWriter{ResponseRecorder: httptest.NewRecorder()}
	copyN(&statusRecorder{ResponseWriter: inner, status: http.StatusOK})
	if !inner.used {
		t.Error("io.CopyN didn't reach the underlying writer's ReadFrom")
	}
	if got := inner.Body.String(); got != "hello" {
		t.Errorf("body = %q, want hello", got)
	}

	// Without ReadFrom underneath, it falls back to a plain copy.
	plain := httptest.NewRecorder()
	copyN(&statusRecorder{ResponseWriter: plain, status: http.StatusOK})
	if got := plain.Body.String(); got != "hello" {
		t.Errorf("fallback body = %q, want hello", got)
	}
}

func TestServeErrors(t *testing.T) {
	ready := func(int) { t.Error("ready called on error") }

	if err := serve(context.Background(), config{host: "127.0.0.1", dir: filepath.Join(t.TempDir(), "missing")}, io.Discard, ready); err == nil {
		t.Error("missing directory: want error")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port, _ := strconv.Atoi(strings.TrimPrefix(ln.Addr().String(), "127.0.0.1:"))
	if err := serve(context.Background(), config{host: "127.0.0.1", port: port, dir: t.TempDir()}, io.Discard, ready); err == nil {
		t.Error("port in use: want error")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
