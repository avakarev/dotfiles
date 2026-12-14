package main

import (
	"bufio"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is a time source the tests move forward by hand.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestSessions(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1e9, 0)}
	const grace = 10 * time.Second
	s := newSessions(clock.now, grace)

	if s.valid("unknown") || s.attach("unknown") {
		t.Error("unknown token is valid")
	}

	// A fresh login is valid for grace, until its first page opens.
	tok := s.create()
	if len(tok) < 26 {
		t.Errorf("token %q is too short", tok)
	}
	clock.add(grace - time.Second)
	if !s.valid(tok) || !s.attach(tok) {
		t.Fatal("session ended before grace")
	}

	// With a page open it stays valid, however long it's open.
	clock.add(24 * time.Hour)
	if !s.valid(tok) {
		t.Error("session ended while a page was open")
	}

	// Going to the next page: the old one closes, the new one opens.
	if !s.attach(tok) {
		t.Fatal("attach failed")
	}
	s.detach(tok)
	clock.add(24 * time.Hour)
	if !s.valid(tok) {
		t.Error("session ended while a second page was open")
	}

	// The last page closes: valid for grace, then gone for good.
	s.detach(tok)
	clock.add(grace - time.Second)
	if !s.valid(tok) {
		t.Error("session ended right after the last page closed, want grace")
	}
	clock.add(time.Second)
	if s.valid(tok) || s.attach(tok) {
		t.Error("session still valid after grace")
	}

	// Ended sessions are dropped when the next one is created.
	s.create()
	if len(s.m) != 1 {
		t.Errorf("%d sessions kept, want 1", len(s.m))
	}
}

func TestLocalPath(t *testing.T) {
	for in, want := range map[string]string{
		"/":                    "/",
		"/sub/file.txt?x=1":    "/sub/file.txt?x=1",
		"":                     "/",
		"//evil.example/":      "/",
		"/\\evil.example/":     "/",
		"https://evil.example": "/",
		"relative":             "/",
	} {
		if got := localPath(in); got != want {
			t.Errorf("localPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHumanSize(t *testing.T) {
	for n, want := range map[int64]string{
		0:          "0 B",
		1023:       "1023 B",
		1024:       "1.0 KB",
		1536:       "1.5 KB",
		10 * 1024:  "10 KB",
		5 << 20:    "5.0 MB",
		1234 << 20: "1.2 GB",
		3 << 40:    "3.0 TB",
		1 << 60:    "1024 PB",
	} {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestListing(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "index.html"), "<h1>site</h1>")
	writeFile(t, filepath.Join(dir, "b.txt"), "b")
	writeFile(t, filepath.Join(dir, "A.txt"), "a")
	writeFile(t, filepath.Join(dir, "<script>.txt"), "x")
	writeFile(t, filepath.Join(dir, "a:b.txt"), "x")
	writeFile(t, filepath.Join(dir, "zdir", "inner.txt"), "inner")
	writeFile(t, filepath.Join(dir, ".env"), "secret")
	if err := os.Symlink("zdir", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	h := testApp(t, dir)

	status, body, _ := getAuth(t, h, "/", testPassword)
	if status != http.StatusOK {
		t.Fatalf("GET / = %d", status)
	}
	if strings.Contains(body, "<h1>site</h1>") {
		t.Error("GET / served index.html, want a listing")
	}
	for _, want := range []string{
		`<a href="index.html" target="_blank" rel="noopener">index.html</a>`, // files open in a new tab
		`<a href="zdir/">zdir/</a>`, // directories in this one
		`<a href="link/">link/</a>`, // a symlink to a directory is listed as one
		`&lt;script&gt;.txt`,        // names are escaped
		`href="./a:b.txt"`,          // not read as a URL scheme
		`new EventSource("/.servethis/alive")`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("listing is missing %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, ".env") {
		t.Errorf("listing shows .env:\n%s", body)
	}
	// Directories first, then files by name, ignoring case.
	order := []string{"link/", "zdir/", "A.txt", "a:b.txt", "b.txt", "index.html"}
	last := -1
	for _, name := range order {
		i := strings.Index(body, ">"+name+"<")
		if i < last {
			t.Errorf("%s is listed out of order", name)
		}
		last = i
	}
	if strings.Contains(body, `href="../"`) {
		t.Error("the root listing links to its parent")
	}

	if _, body, _ := getAuth(t, h, "/zdir/", testPassword); !strings.Contains(body, `href="../"`) || !strings.Contains(body, "inner.txt") {
		t.Errorf("GET /zdir/ = %s", body)
	}
	if _, body, _ := getAuth(t, h, "/index.html", testPassword); body != "<h1>site</h1>" {
		t.Errorf("GET /index.html = %q, want the file itself", body)
	}

	for path, want := range map[string]string{"/zdir": "zdir/", "/zdir?x=1": "zdir/?x=1", "/b.txt/": "../b.txt"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("", testPassword)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if loc := rec.Header().Get("Location"); rec.Code != http.StatusMovedPermanently || loc != want {
			t.Errorf("GET %s = %d to %q, want 301 to %q", path, rec.Code, loc, want)
		}
	}

	req := httptest.NewRequest(http.MethodPost, "/b.txt", nil)
	req.SetBasicAuth("", testPassword)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /b.txt = %d, want 405", rec.Code)
	}
}

// TestLoginSession goes through what a browser does: the login page, the
// form, the listing with its presence connection, and closing the page.
func TestLoginSession(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "file.txt"), "shared-file-body")
	a := testApp(t, dir)
	clock := &fakeClock{t: time.Unix(1e9, 0)}
	a.sessions = newSessions(clock.now, 10*time.Second)
	srv := httptest.NewServer(a)
	defer srv.Close()
	defer a.close() // before srv.Close, which waits for the alive connection

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := client.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	login := func(pw, next string) (int, string) {
		t.Helper()
		resp, err := client.PostForm(srv.URL+loginPath, url.Values{"password": {pw}, "next": {next}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	if status, body := get("/file.txt"); status != http.StatusUnauthorized || !strings.Contains(body, `value="/file.txt"`) {
		t.Fatalf("GET /file.txt before login = %d, want 401 with a login page coming back here:\n%s", status, body)
	}
	if status, body := login("wrong", "/file.txt"); status != http.StatusUnauthorized || !strings.Contains(body, "Wrong password") {
		t.Errorf("wrong password = %d:\n%s", status, body)
	}
	// The client follows the redirect to next.
	if status, body := login(testPassword, "/file.txt"); status != http.StatusOK || body != "shared-file-body" {
		t.Fatalf("login = %d %q, want the file", status, body)
	}
	u, _ := url.Parse(srv.URL)
	cookies := jar.Cookies(u)
	if len(cookies) != 1 || cookies[0].Name != "c" {
		t.Fatalf("cookies = %v, want the session cookie", cookies)
	}

	// Open the listing's presence connection, like the page's EventSource.
	ctx, closePage := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+alivePath, nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("alive = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if line, _ := bufio.NewReader(resp.Body).ReadString('\n'); line != ": alive\n" {
		t.Errorf("alive sent %q", line)
	}

	// However long the page stays open, the session lasts.
	clock.add(48 * time.Hour)
	if status, _ := get("/file.txt"); status != http.StatusOK {
		t.Errorf("GET with the page open = %d, want 200", status)
	}

	// Close the page and wait until the server has noticed.
	closePage()
	_ = resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for !pagesClosed(a) {
		if time.Now().After(deadline) {
			t.Fatal("the server didn't notice the closed page")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status, _ := get("/file.txt"); status != http.StatusOK {
		t.Errorf("GET right after closing = %d, want 200 (grace)", status)
	}
	clock.add(10 * time.Second)
	if status, body := get("/file.txt"); status != http.StatusUnauthorized || !strings.Contains(body, `name="password"`) {
		t.Errorf("GET after the page closed = %d, want the login page", status)
	}

	// A page left open after the session ended gets 401 and reloads.
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+alivePath, nil)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("alive after the session ended = %d, want 401", resp.StatusCode)
	}
}

// pagesClosed reports whether no session has an open page.
func pagesClosed(a *app) bool {
	a.sessions.mu.Lock()
	defer a.sessions.mu.Unlock()
	for _, s := range a.sessions.m {
		if s.pages > 0 {
			return false
		}
	}
	return true
}

func TestAliveEndsOnClose(t *testing.T) {
	a := testApp(t, t.TempDir())
	token := a.sessions.create()
	req := httptest.NewRequest(http.MethodGet, alivePath, nil)
	req.AddCookie(&http.Cookie{Name: "c", Value: token}) // #nosec G124 -- test request

	done := make(chan struct{})
	go func() {
		a.ServeHTTP(httptest.NewRecorder(), req)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	a.close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("alive didn't return after close, a shutdown would wait for it")
	}
}

// testApp returns the app for dir, with password testPassword, session
// cookie "c" and no delay after a wrong password.
func testApp(t *testing.T, dir string) *app {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	a := newApp(rootFS{root: root}, testPassword, "c", log.New(io.Discard, "", 0))
	a.failDelay = 0
	return a
}
