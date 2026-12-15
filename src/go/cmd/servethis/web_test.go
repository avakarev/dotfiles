package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// The tests that need time to pass run in a synctest bubble, where time is
// fake: time.Sleep returns as soon as every goroutine of the test is
// blocked, with the clock moved forward.

func TestSessions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const grace, maxAge = 10 * time.Second, 72 * time.Hour
		s := newSessions(grace, maxAge)

		if s.valid("unknown") || s.attach("unknown") {
			t.Error("unknown token is valid")
		}

		// A fresh login is valid for grace, until its first page opens.
		tok := s.create()
		if len(tok) < 26 {
			t.Errorf("token %q is too short", tok)
		}
		time.Sleep(grace - time.Second)
		if !s.valid(tok) || !s.attach(tok) {
			t.Fatal("session ended before grace")
		}

		// With a page open it stays valid, up to maxAge.
		time.Sleep(24 * time.Hour)
		if !s.valid(tok) {
			t.Error("session ended while a page was open")
		}

		// Going to the next page: the old one closes, the new one opens.
		if !s.attach(tok) {
			t.Fatal("attach failed")
		}
		s.detach(tok)
		time.Sleep(24 * time.Hour)
		if !s.valid(tok) {
			t.Error("session ended while a second page was open")
		}

		// The last page closes: valid for grace, then gone for good.
		s.detach(tok)
		time.Sleep(grace - time.Second)
		if !s.valid(tok) {
			t.Error("session ended right after the last page closed, want grace")
		}
		time.Sleep(time.Second)
		if s.valid(tok) || s.attach(tok) {
			t.Error("session still valid after grace")
		}

		// Ended sessions are dropped when the next one is created.
		tok = s.create()
		if len(s.m) != 1 {
			t.Errorf("%d sessions kept, want 1", len(s.m))
		}

		// Even with a page open, a session ends maxAge after the login.
		if !s.attach(tok) {
			t.Fatal("attach failed")
		}
		time.Sleep(maxAge - time.Second)
		if !s.valid(tok) {
			t.Error("session ended before maxAge")
		}
		time.Sleep(time.Second)
		if s.valid(tok) || s.attach(tok) {
			t.Error("session still valid after maxAge")
		}
		s.detach(tok) // the page closing afterwards is fine
	})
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
		// Browsers drop tabs and newlines, which leaves //evil.example.
		"/\t/evil.example":   "/",
		"/\n/evil.example":   "/",
		"/\r\n/evil.example": "/",
		"/sub/\x00file":      "/",
		"/sub/\x7ffile":      "/",
		"/a b/ü.txt":         "/a b/ü.txt",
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
		10179:      "9.9 KB",
		10199:      "10 KB",  // 9.96 KB, rounded up to 10
		1048166:    "1.0 MB", // 1023.6 KB, rounded up to 1024
		1048063:    "1023 KB",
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

	for _, name := range []string{"a#b", "a?b", "100%", "a:b", "a b"} {
		writeFile(t, filepath.Join(dir, "sub", name, "f.txt"), "x")
	}
	for _, tt := range []struct {
		target, want string
		status       int
	}{
		{"/zdir", "/zdir/", http.StatusMovedPermanently},
		{"/zdir?x=1", "/zdir/?x=1", http.StatusMovedPermanently},
		{"/b.txt/", "/b.txt", http.StatusMovedPermanently},
		{"/sub/a%23b", "/sub/a%23b/", http.StatusMovedPermanently}, // names stay escaped
		{"/sub/a%3Fb", "/sub/a%3Fb/", http.StatusMovedPermanently},
		{"/sub/100%25", "/sub/100%25/", http.StatusMovedPermanently},
		{"/sub/a:b", "/sub/a:b/", http.StatusMovedPermanently},
		{"/sub/a%20b", "/sub/a%20b/", http.StatusMovedPermanently},
		// The mux cleans unclean paths before anything else.
		{"/zdir/./", "/zdir/", http.StatusTemporaryRedirect},
		{"/zdir//", "/zdir/", http.StatusTemporaryRedirect},
		{"/zdir/../", "/", http.StatusTemporaryRedirect},
	} {
		req := httptest.NewRequest(http.MethodGet, tt.target, nil)
		req.SetBasicAuth("", testPassword)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if loc := rec.Header().Get("Location"); rec.Code != tt.status || loc != tt.want {
			t.Errorf("GET %s = %d to %q, want %d to %q", tt.target, rec.Code, loc, tt.status, tt.want)
		}
	}
	// Following the redirect gets the listing of that directory.
	if status, body, _ := getAuth(t, h, "/sub/a%23b/", testPassword); status != http.StatusOK || !strings.Contains(body, "f.txt") {
		t.Errorf("GET /sub/a%%23b/ = %d, want its listing:\n%s", status, body)
	}

	for method, allow := range map[string]string{
		http.MethodPost:   "GET, HEAD",
		http.MethodDelete: "GET, HEAD",
	} {
		req := httptest.NewRequest(method, "/b.txt", nil)
		req.SetBasicAuth("", testPassword)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != allow {
			t.Errorf("%s /b.txt = %d, Allow %q; want 405, Allow %q", method, rec.Code, rec.Header().Get("Allow"), allow)
		}
	}
	if status, body, _ := getAuth(t, h, "/b.txt", testPassword); status != http.StatusOK || body != "b" {
		t.Errorf("GET /b.txt = %d %q", status, body)
	}
	req := httptest.NewRequest(http.MethodHead, "/b.txt", nil)
	req.SetBasicAuth("", testPassword)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Length") != "1" {
		t.Errorf("HEAD /b.txt = %d, Content-Length %q; want 200, 1", rec.Code, rec.Header().Get("Content-Length"))
	}
}

// pipeNet is an in-memory network for an http.Server and its clients, so
// they can run in a synctest bubble: each dial makes a net.Pipe, returns
// one end and hands the other to the server's Accept.
type pipeNet struct {
	conns     chan net.Conn
	done      chan struct{}
	closeOnce sync.Once
}

func newPipeNet() *pipeNet {
	return &pipeNet{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (p *pipeNet) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.done:
		return nil, net.ErrClosed
	}
}

func (p *pipeNet) Close() error {
	p.closeOnce.Do(func() { close(p.done) })
	return nil
}

func (p *pipeNet) Addr() net.Addr { return pipeAddr{} }

func (p *pipeNet) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	server, client := net.Pipe()
	select {
	case p.conns <- server:
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.done:
		return nil, net.ErrClosed
	}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

// TestLoginSession goes through what a browser does: the login page, the
// form, the listing with its presence connection, and closing the page.
func TestLoginSession(t *testing.T) {
	synctest.Test(t, testLoginSession)
}

func testLoginSession(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "file.txt"), "shared-file-body")
	a := testApp(t, dir)
	const grace = 10 * time.Second
	a.sessions = newSessions(grace, sessionMaxAge)

	pn := newPipeNet()
	srv := &http.Server{Handler: a, ReadHeaderTimeout: readHeaderTimeout}
	go func() { _ = srv.Serve(pn) }()
	tr := &http.Transport{DialContext: pn.DialContext}
	// Deferred calls run last first: the presence connections end, then
	// the server and its connections close, so the bubble's goroutines exit.
	defer tr.CloseIdleConnections()
	defer func() { _ = srv.Close() }()
	defer a.close()

	const base = "http://servethis.test"
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Transport: tr}
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := client.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	login := func(pw, next string) (int, string) {
		t.Helper()
		resp, err := client.PostForm(base+loginPath, url.Values{"password": {pw}, "next": {next}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	status, body := get("/file.txt")
	if status != http.StatusUnauthorized || !strings.Contains(body, `value="/file.txt"`) {
		t.Fatalf("GET /file.txt before login = %d, want 401 with a login page coming back here:\n%s", status, body)
	}
	if !strings.Contains(body, `action="`+loginPath+`"`) {
		t.Errorf("login page doesn't post to %s:\n%s", loginPath, body)
	}
	if status, body := login("wrong", "/file.txt"); status != http.StatusUnauthorized || !strings.Contains(body, "Wrong password") {
		t.Errorf("wrong password = %d:\n%s", status, body)
	}
	// The client follows the redirect to next.
	if status, body := login(testPassword, "/file.txt"); status != http.StatusOK || body != "shared-file-body" {
		t.Fatalf("login = %d %q, want the file", status, body)
	}
	u, _ := url.Parse(base)
	cookies := jar.Cookies(u)
	if len(cookies) != 1 || cookies[0].Name != "c" {
		t.Fatalf("cookies = %v, want the session cookie", cookies)
	}

	// Open the listing's presence connection, like the page's EventSource.
	ctx, closePage := context.WithCancel(t.Context())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+alivePath, nil)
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

	// While the page stays open, the session lasts.
	time.Sleep(sessionMaxAge / 2)
	if status, _ := get("/file.txt"); status != http.StatusOK {
		t.Errorf("GET with the page open = %d, want 200", status)
	}

	// Close the page and wait until the server has noticed.
	closePage()
	_ = resp.Body.Close()
	synctest.Wait()
	if !pagesClosed(a) {
		t.Fatal("the server didn't notice the closed page")
	}
	time.Sleep(grace - time.Second)
	if status, _ := get("/file.txt"); status != http.StatusOK {
		t.Errorf("GET right after closing = %d, want 200 (grace)", status)
	}
	time.Sleep(time.Second)
	if status, body := get("/file.txt"); status != http.StatusUnauthorized || !strings.Contains(body, `name="password"`) {
		t.Errorf("GET after the page closed = %d, want the login page", status)
	}

	// A page left open after the session ended gets 401 and reloads.
	req, _ = http.NewRequestWithContext(t.Context(), http.MethodGet, base+alivePath, nil)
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

// TestAliveEndsOnClose checks that a presence connection, which otherwise
// stays open as long as its page, ends on close, so a shutdown doesn't
// wait for it.
func TestAliveEndsOnClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := testApp(t, t.TempDir())
		token := a.sessions.create()
		req := httptest.NewRequest(http.MethodGet, alivePath, nil)
		req.AddCookie(&http.Cookie{Name: "c", Value: token}) // #nosec G124 -- test request

		done := make(chan struct{})
		go func() {
			a.ServeHTTP(httptest.NewRecorder(), req)
			close(done)
		}()

		// Blocked with the page attached, however long it waits.
		time.Sleep(time.Hour)
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("alive returned with the page still open")
		default:
		}
		if pagesClosed(a) {
			t.Fatal("alive didn't attach the page to its session")
		}

		a.close()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("alive didn't return after close, a shutdown would wait for it")
		}
		if !pagesClosed(a) {
			t.Error("alive returned without detaching the page")
		}
	})
}

// TestAliveEndsAtMaxAge checks that an open page doesn't keep its session
// beyond sessionMaxAge: its presence connection ends, and the page reloads
// to the login page.
func TestAliveEndsAtMaxAge(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := testApp(t, t.TempDir())
		token := a.sessions.create()
		req := httptest.NewRequest(http.MethodGet, alivePath, nil)
		req.AddCookie(&http.Cookie{Name: "c", Value: token}) // #nosec G124 -- test request

		start := time.Now()
		done := make(chan time.Duration, 1)
		go func() {
			a.ServeHTTP(httptest.NewRecorder(), req)
			done <- time.Since(start)
		}()

		time.Sleep(sessionMaxAge - time.Minute)
		synctest.Wait()
		select {
		case d := <-done:
			t.Fatalf("alive ended after %v, before sessionMaxAge", d)
		default:
		}

		if d := <-done; d < sessionMaxAge || d > sessionMaxAge+aliveInterval {
			t.Errorf("alive ended after %v, want within %v after %v", d, aliveInterval, sessionMaxAge)
		}
		if a.sessions.valid(token) {
			t.Error("session still valid after sessionMaxAge")
		}
	})
}

// TestPasswordThrottle checks that passwords, from the form and Basic Auth
// alike, are checked one at a time, and a wrong one holds up the next check
// by failDelay.
func TestPasswordThrottle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := testApp(t, t.TempDir())
		a.failDelay = time.Second

		type result struct {
			status  int
			elapsed time.Duration
		}
		// try sends password pw with the login form or Basic Auth.
		try := func(ctx context.Context, form bool, pw string) result {
			var req *http.Request
			if form {
				body := strings.NewReader(url.Values{"password": {pw}}.Encode())
				req = httptest.NewRequestWithContext(ctx, http.MethodPost, loginPath, body)
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			} else {
				req = httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
				req.SetBasicAuth("", pw)
			}
			start := time.Now()
			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, req)
			return result{rec.Code, time.Since(start)}
		}
		goTry := func(ctx context.Context, form bool, pw string) <-chan result {
			c := make(chan result, 1)
			go func() { c <- try(ctx, form, pw) }()
			return c
		}
		bg := context.Background()

		// The right password, with nothing else going on, gets in at once.
		if r := try(bg, false, testPassword); r.status != http.StatusOK || r.elapsed != 0 {
			t.Errorf("right password = %+v, want 200 at once", r)
		}
		if r := try(bg, true, testPassword); r.status != http.StatusSeeOther || r.elapsed != 0 {
			t.Errorf("right password in the form = %+v, want 303 at once", r)
		}

		// Wrong passwords sent at once are answered one per failDelay.
		var tries []<-chan result
		for _, form := range []bool{false, true, false} {
			tries = append(tries, goTry(bg, form, "wrong"))
		}
		var got []time.Duration
		for _, c := range tries {
			r := <-c
			if r.status != http.StatusUnauthorized {
				t.Errorf("wrong password = %d, want 401", r.status)
			}
			got = append(got, r.elapsed)
		}
		slices.Sort(got)
		if want := []time.Duration{time.Second, 2 * time.Second, 3 * time.Second}; !slices.Equal(got, want) {
			t.Errorf("wrong passwords answered after %v, want %v", got, want)
		}

		// The right password waits for a wrong one being checked, even when
		// the client that sent the wrong one gave up.
		ctx, cancel := context.WithCancel(bg)
		wrong := goTry(ctx, false, "wrong")
		synctest.Wait() // until it holds up the next check
		cancel()
		if r := try(bg, false, testPassword); r.status != http.StatusOK || r.elapsed != time.Second {
			t.Errorf("right password after a wrong one = %+v, want 200 after 1s", r)
		}
		<-wrong

		// A shutdown doesn't wait for the delay.
		wrong = goTry(bg, true, "wrong")
		synctest.Wait()
		a.close()
		if r := <-wrong; r.elapsed != 0 {
			t.Errorf("wrong password during shutdown answered after %v, want at once", r.elapsed)
		}
	})
}

// TestLoginCrossOrigin checks that the login form can't be posted from
// another site, while the page's own form and clients like curl still work.
func TestLoginCrossOrigin(t *testing.T) {
	a := testApp(t, t.TempDir())
	for _, tt := range []struct {
		name    string
		headers map[string]string
		status  int
	}{
		{"same origin", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://servethis.test"}, http.StatusSeeOther},
		{"no browser headers", nil, http.StatusSeeOther},
		{"old browser, same origin", map[string]string{"Origin": "http://servethis.test"}, http.StatusSeeOther},
		{"cross site", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "http://evil.example"}, http.StatusForbidden},
		{"same site, other port", map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://servethis.test:9000"}, http.StatusForbidden},
		{"old browser, other origin", map[string]string{"Origin": "http://evil.example"}, http.StatusForbidden},
	} {
		body := strings.NewReader(url.Values{"password": {testPassword}, "next": {"/"}}.Encode())
		req := httptest.NewRequest(http.MethodPost, "http://servethis.test"+loginPath, body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range tt.headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		if rec.Code != tt.status {
			t.Errorf("%s: POST %s = %d, want %d", tt.name, loginPath, rec.Code, tt.status)
		}
		if setCookie := rec.Header().Get("Set-Cookie"); tt.status == http.StatusForbidden && setCookie != "" {
			t.Errorf("%s: rejected login set a cookie: %s", tt.name, setCookie)
		}
	}
}

// TestLoginTimeout checks that a client sending the login form slowly is
// cut off, rather than keeping the connection open.
func TestLoginTimeout(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.loginTimeout = 100 * time.Millisecond
	srv := httptest.NewServer(a)
	defer srv.Close()

	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// The headers and the start of the body, and then nothing.
	if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: test\r\n"+
		"Content-Type: application/x-www-form-urlencoded\r\nContent-Length: 100\r\n\r\npassword=", loginPath); err != nil {
		t.Fatal(err)
	}

	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no response to a stalled login form: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("stalled login form = %d, want 400", resp.StatusCode)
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
