package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
)

func TestParseArgs(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want config
	}{
		{nil, config{host: defaultHost, port: defaultPort, open: true}},
		{[]string{"3000"}, config{host: defaultHost, port: 3000, open: true}},
		{[]string{"0"}, config{host: defaultHost, port: 0, open: true}},
		{[]string{"-host", "0.0.0.0", "-no-open", "9000"}, config{host: "0.0.0.0", port: 9000, open: false}},
		{[]string{"-dotfiles"}, config{host: defaultHost, port: defaultPort, open: true, dotfiles: true}},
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
		{[]string{"-bogus"}, cli.ErrFlags},
		{[]string{"-1"}, cli.ErrFlags}, // parsed as a flag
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

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var logs syncBuffer
	ports := make(chan int, 1)
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, config{host: "127.0.0.1", port: 0, dir: dir, password: testPassword}, &logs, func(p int) { ports <- p })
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
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+strings.TrimPrefix(path, "/"), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("", testPassword)
		resp, err := http.DefaultClient.Do(req) // #nosec G107 G704 -- local test server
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

	wantHeaders := func(path string, header http.Header, want map[string]string) {
		t.Helper()
		for k, v := range want {
			if got := header.Get(k); got != v {
				t.Errorf("GET %s: %s = %q, want %q", path, k, got, v)
			}
		}
	}
	if status, body, header := get("/hello.txt"); status != http.StatusOK || body != "hello" {
		t.Errorf("GET /hello.txt = %d %q, want 200 \"hello\"", status, body)
	} else {
		wantHeaders("/hello.txt", header, map[string]string{
			"Cache-Control":           "no-store",
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": "sandbox",
		})
	}
	if status, body, header := get("/"); status != http.StatusOK || !strings.Contains(body, "hello.txt") || !strings.Contains(body, "sub/") {
		t.Errorf("GET / = %d, want a listing with hello.txt and sub/:\n%s", status, body)
	} else {
		wantHeaders("/", header, map[string]string{
			"X-Content-Type-Options":  "nosniff",
			"Content-Security-Policy": "frame-ancestors 'none'",
		})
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

	for _, want := range []string{"127.0.0.1:", "GET /hello.txt 200", "GET /missing 404"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log is missing %q:\n%s", want, logs.String())
		}
	}
}

// TestServeCutsOffDownloads checks that a stop doesn't wait longer than
// shutdownTimeout for a download that doesn't finish, and isn't an error.
func TestServeCutsOffDownloads(t *testing.T) {
	old := shutdownTimeout
	shutdownTimeout = 100 * time.Millisecond
	t.Cleanup(func() { shutdownTimeout = old })

	// Bigger than the socket buffers, so the download stalls unread.
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "big.bin"), strings.Repeat("x", 64<<20))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var logs syncBuffer
	ports := make(chan int, 1)
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, config{host: "127.0.0.1", dir: dir, password: testPassword}, &logs, func(p int) { ports <- p })
	}()
	var port int
	select {
	case port = <-ports:
	case err := <-done:
		t.Fatalf("serve returned early: %v", err)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, serverURLs("127.0.0.1", port, nil)[0]+"big.bin", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("", testPassword)
	client := &http.Client{Transport: &http.Transport{}}
	resp, err := client.Do(req) // #nosec G704 -- local test server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve with a stalled download: %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve didn't return, it waits for the stalled download")
	}
	if d := time.Since(start); d < shutdownTimeout {
		t.Errorf("serve returned after %v, before shutdownTimeout", d)
	}
	if !strings.Contains(logs.String(), "cutting off downloads") {
		t.Errorf("log doesn't say the download was cut off:\n%s", logs.String())
	}
	if _, err := io.Copy(io.Discard, resp.Body); err == nil {
		t.Error("the download finished, want it cut off")
	}
}

const testPassword = "correct horse"

// getAuth sends a GET request for path to h, with the password if it's not
// empty, and returns the status, body and response headers.
func getAuth(t *testing.T, h http.Handler, path, password string) (int, string, http.Header) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if password != "" {
		req.SetBasicAuth("anyone", password)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String(), rec.Header()
}

func TestBasicAuth(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "file.txt"), "shared-file-body")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	var logs strings.Builder
	h := newApp(rootFS{root: root}, testPassword, "c", log.New(&logs, "", 0))
	h.failDelay = 0 // TestPasswordThrottle covers the delay

	for _, path := range []string{"/", "/file.txt", "/missing"} {
		for _, pw := range []string{"", "wrong", testPassword + " ", "correct"} {
			status, body, header := getAuth(t, h, path, pw)
			if status != http.StatusUnauthorized || strings.Contains(body, "shared-file-body") || !strings.Contains(body, `name="password"`) {
				t.Errorf("GET %s with password %q = %d %q, want 401 with the login page", path, pw, status, body)
			}
			// A Basic challenge would make browsers show their login dialog.
			if auth := header.Get("WWW-Authenticate"); auth != "" {
				t.Errorf("GET %s: WWW-Authenticate = %q, want none", path, auth)
			}
		}
	}

	// Any user name works, including none.
	for _, user := range []string{"", "anyone"} {
		req := httptest.NewRequest(http.MethodGet, "/file.txt", nil)
		req.SetBasicAuth(user, testPassword)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != "shared-file-body" {
			t.Errorf("user %q with the password: GET /file.txt = %d %q, want 200", user, rec.Code, rec.Body.String())
		}
	}

	if !strings.Contains(logs.String(), "GET /file.txt 401") {
		t.Errorf("failed logins aren't logged:\n%s", logs.String())
	}
}

func TestReadPassword(t *testing.T) {
	for _, tt := range []struct {
		in, want string
		err      error
	}{
		{"secret\n", "secret", nil},
		{"secret\r\n", "secret", nil},
		{"no newline", "no newline", nil},
		{" spaces count \nsecond line\n", " spaces count ", nil},
		{"\n", "", errNoPassword},
		{"", "", errNoPassword},
	} {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, tt.in); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()
		got, err := readPassword(r, io.Discard)
		_ = r.Close()
		if got != tt.want || !errors.Is(err, tt.err) {
			t.Errorf("readPassword(%q) = %q, %v; want %q, %v", tt.in, got, err, tt.want, tt.err)
		}
	}
}

func TestDotfiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "visible.txt"), "visible")
	writeFile(t, filepath.Join(dir, ".env"), "TOKEN=secret")
	writeFile(t, filepath.Join(dir, ".git", "config"), "[core]")
	writeFile(t, filepath.Join(dir, "sub", ".hidden"), "hidden")
	writeFile(t, filepath.Join(dir, "sub", "page.txt"), "page")
	for link, target := range map[string]string{
		"env.txt":  ".env", // links to dotfiles are as hidden as their target
		"repo":     ".git",
		"sub/up":   "../.env",
		"chain":    "sub/up", // through another link
		"sub/ok":   "../visible.txt",
		"dirlink":  "sub",
		"loop":     "loop",
		"absolute": filepath.Join(dir, ".env"), // os.Root doesn't follow these
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	logger := log.New(io.Discard, "", 0)
	get := func(h http.Handler, path string) (int, string) {
		t.Helper()
		status, body, _ := getAuth(t, h, path, testPassword)
		return status, body
	}

	hidden := newApp(rootFS{root: root}, testPassword, "c", logger)
	for path, want := range map[string]int{
		"/visible.txt":      http.StatusOK,
		"/sub/page.txt":     http.StatusOK,
		"/.env":             http.StatusNotFound,
		"/.git/config":      http.StatusNotFound,
		"/.git/":            http.StatusNotFound,
		"/sub/.hidden":      http.StatusNotFound,
		"/visible.txt/x":    http.StatusNotFound,          // a path through a file
		"/sub/../.env":      http.StatusTemporaryRedirect, // the mux cleans it to /.env first
		"/%2eenv":           http.StatusNotFound,          // URL-encoded "."
		"/sub/.%2e/.git/":   http.StatusNotFound,          // not cleaned by the mux, but by serveFiles
		"/missing/page.txt": http.StatusNotFound,
		"/env.txt":          http.StatusNotFound,
		"/repo":             http.StatusNotFound,
		"/repo/":            http.StatusNotFound,
		"/repo/config":      http.StatusNotFound,
		"/sub/up":           http.StatusNotFound,
		"/chain":            http.StatusNotFound,
		"/loop":             http.StatusNotFound,
		"/absolute":         http.StatusNotFound,
		"/sub/ok":           http.StatusOK,
		"/dirlink/page.txt": http.StatusOK,
		"/dirlink/ok":       http.StatusOK,
	} {
		if status, body := get(hidden, path); status != want {
			t.Errorf("GET %s = %d %q, want %d", path, status, body, want)
		}
	}
	for path, tt := range map[string]struct{ want, hide []string }{
		"/":     {[]string{"visible.txt", "dirlink/"}, []string{"env.txt", "repo", "chain"}},
		"/sub/": {[]string{"page.txt", "ok"}, []string{"up"}},
	} {
		status, body := get(hidden, path)
		for _, name := range tt.want {
			if status != http.StatusOK || !strings.Contains(body, ">"+name+"<") {
				t.Errorf("GET %s = %d, want a listing with %s:\n%s", path, status, name, body)
			}
		}
		for _, name := range tt.hide {
			if strings.Contains(body, ">"+name+"<") || strings.Contains(body, ">"+name+"/<") {
				t.Errorf("GET %s lists %s:\n%s", path, name, body)
			}
		}
		for _, name := range []string{".env", ".git", ".hidden"} {
			if strings.Contains(body, name) {
				t.Errorf("GET %s lists %s:\n%s", path, name, body)
			}
		}
	}

	all := newApp(rootFS{root: root, dotfiles: true}, testPassword, "c", logger)
	for path, want := range map[string]string{
		"/.env":        "TOKEN=secret",
		"/.git/config": "[core]",
		"/sub/.hidden": "hidden",
		"/env.txt":     "TOKEN=secret",
		"/repo/config": "[core]",
	} {
		if status, body := get(all, path); status != http.StatusOK || body != want {
			t.Errorf("-dotfiles: GET %s = %d %q, want 200 %q", path, status, body, want)
		}
	}
	if _, body := get(all, "/"); !strings.Contains(body, ".env") {
		t.Errorf("-dotfiles: listing is missing .env:\n%s", body)
	}
}

func TestRootFSOpen(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "a")
	for _, name := range []string{".a", ".b", ".c"} {
		writeFile(t, filepath.Join(dir, name), name)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	fsys := rootFS{root: root}

	// Regular files are the *os.File itself, which sendfile(2) needs.
	f, err := fsys.Open("/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.(*os.File); !ok {
		t.Errorf("Open(/a.txt) = %T, want *os.File", f)
	}
	_ = f.Close()

	// Reading one entry at a time skips over the hidden ones.
	d, err := fsys.Open("/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	var names []string
	for {
		entries, err := d.(fs.ReadDirFile).ReadDir(1)
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			t.Fatal("ReadDir(1) returned nothing and no error")
		}
	}
	if !slices.Equal(names, []string{"a.txt"}) {
		t.Errorf("ReadDir(1) entries = %q, want [a.txt]", names)
	}
}

// TestSpecialFiles checks that a named pipe, which blocks whoever opens it
// until something writes to it, gets a 404 at once, also through a symlink,
// and isn't listed.
func TestSpecialFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "a")
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("pipe", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	h := testApp(t, dir)

	for _, path := range []string{"/pipe", "/link"} {
		done := make(chan int, 1)
		go func() {
			status, _, _ := getAuth(t, h, path, testPassword)
			done <- status
		}()
		select {
		case status := <-done:
			if status != http.StatusNotFound {
				t.Errorf("GET %s = %d, want 404", path, status)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("GET %s is stuck opening the pipe", path)
		}
	}

	status, body, _ := getAuth(t, h, "/", testPassword)
	if status != http.StatusOK || !strings.Contains(body, "a.txt") {
		t.Fatalf("GET / = %d:\n%s", status, body)
	}
	if strings.Contains(body, "pipe") || strings.Contains(body, "link") {
		t.Errorf("listing shows the pipe:\n%s", body)
	}
}

func TestHasDotName(t *testing.T) {
	for name, want := range map[string]bool{
		".":              false,
		"a/b.txt":        false,
		"a.b/c":          false,
		".env":           true,
		"src/.git":       true,
		"src/.git/x":     true,
		"a/..b":          true,
		"dir/file.d/.x/": true,
	} {
		if got := hasDotName(name); got != want {
			t.Errorf("hasDotName(%q) = %v, want %v", name, got, want)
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

	if err := serve(t.Context(), config{host: "127.0.0.1", dir: t.TempDir()}, io.Discard, ready); !errors.Is(err, errNoPassword) {
		t.Errorf("no password: err = %v, want %v", err, errNoPassword)
	}
	if err := serve(t.Context(), config{host: "127.0.0.1", dir: filepath.Join(t.TempDir(), "missing"), password: testPassword}, io.Discard, ready); err == nil {
		t.Error("missing directory: want error")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port, _ := strconv.Atoi(strings.TrimPrefix(ln.Addr().String(), "127.0.0.1:"))
	if err := serve(t.Context(), config{host: "127.0.0.1", port: port, dir: t.TempDir(), password: testPassword}, io.Discard, ready); err == nil {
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
