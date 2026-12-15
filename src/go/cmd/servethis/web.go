package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"math"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
)

// URLs of servethis' own endpoints. They start with ".", so they can't
// collide with a served file unless -dotfiles is set and there really is a
// .servethis directory.
const (
	loginPath = "/.servethis/login"
	alivePath = "/.servethis/alive"
)

const (
	// sessionGrace is how long a session outlives its last open page. It
	// covers going from one listing to the next and reloading a page.
	sessionGrace = 15 * time.Second
	// sessionMaxAge ends a session however long its pages stay open, so a
	// cookie read off the (unencrypted) network doesn't work forever.
	sessionMaxAge = 12 * time.Hour
	// aliveInterval is how often an open page's connection gets a comment
	// line, so a dead connection is noticed even if the client vanished. It
	// is also how often the session is checked for sessionMaxAge.
	aliveInterval = 30 * time.Second
	// loginFailDelay is how long a wrong password holds up the next password
	// check, from the form or Basic Auth: see checkPassword.
	loginFailDelay = time.Second
	// loginTimeout limits reading the login form, so a client sending it
	// slowly can't keep the connection open.
	loginTimeout = 10 * time.Second
	maxLoginForm = 4 << 10
)

var (
	//go:embed login.html
	loginHTML string
	//go:embed listing.html
	listingHTML string

	loginTmpl   = template.Must(template.New("login").Parse(loginHTML))
	listingTmpl = template.Must(template.New("listing").Parse(listingHTML))
)

// app is the HTTP handler: the login page, the presence connections of
// open pages, directory listings and files.
//
// A browser logs in on the login page and gets a session cookie. Every
// listing page keeps a connection to alivePath open, and the session ends
// sessionGrace after the last of them closes, i.e. soon after the last
// servethis page in that browser is closed, or after sessionMaxAge.
// Clients like curl can send the password with Basic Auth instead.
//
// Browsers don't separate cookies by port, so the session cookie is also
// sent to any other server on the same host name or IP address, just on a
// different port. That's fine for the files servethis is meant for, shared
// on a trusted network, but means a session is only as private as the other
// servers on this machine.
type app struct {
	fsys         rootFS
	password     [sha256.Size]byte // SHA-256 of the password
	cookie       string            // session cookie name
	sessions     *sessions
	logger       *log.Logger
	failDelay    time.Duration
	loginTimeout time.Duration

	// checking holds a token while a password is checked, so there's only
	// one check at a time; see checkPassword.
	checking chan struct{}

	done      chan struct{} // closed on shutdown, ends the presence connections
	closeOnce sync.Once

	mux     *http.ServeMux
	handler http.Handler // mux, behind cross-origin protection
}

// newApp returns the handler for fsys. cookie names the session cookie;
// browsers don't separate cookies by port, so it should include the port.
func newApp(fsys rootFS, password, cookie string, logger *log.Logger) *app {
	a := &app{
		fsys:         fsys,
		password:     sha256.Sum256([]byte(password)),
		cookie:       cookie,
		sessions:     newSessions(sessionGrace, sessionMaxAge),
		logger:       logger,
		failDelay:    loginFailDelay,
		loginTimeout: loginTimeout,
		checking:     make(chan struct{}, 1),
		done:         make(chan struct{}),
	}

	// The mux redirects unclean paths ("/a/./b", "/a//b", "/a/../b") to
	// clean ones (with a 307) before any handler runs, answers 405 with an Allow header
	// for other methods, and lets "GET" patterns match HEAD too.
	a.mux = http.NewServeMux()
	a.mux.HandleFunc("GET "+alivePath, a.alive)
	a.mux.HandleFunc("GET "+loginPath, func(w http.ResponseWriter, _ *http.Request) {
		a.loginPage(w, http.StatusOK, "/", "")
	})
	a.mux.HandleFunc("POST "+loginPath, a.login)
	a.mux.HandleFunc("GET /", a.files)

	// Browsers send Sec-Fetch-Site (or at least Origin) with a POST, so a
	// login form posted from another site gets a 403. Otherwise such a post,
	// with a wrong password, would show a login page whose next was chosen
	// by that site. GET and HEAD, and clients like curl that send neither
	// header, aren't affected.
	a.handler = http.NewCrossOriginProtection().Handler(a.mux)
	return a
}

// close ends the presence connections, so a server shutdown doesn't wait
// for pages that stay open.
func (a *app) close() { a.closeOnce.Do(func() { close(a.done) }) }

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	rec.Header().Set("Cache-Control", "no-store")
	// Browsers go by the Content-Type, instead of guessing from the content
	// (e.g. running a text file that looks like HTML as a page).
	rec.Header().Set("X-Content-Type-Options", "nosniff")

	a.handler.ServeHTTP(rec, r)

	if r.URL.Path == alivePath {
		return // not logged: it lasts as long as the page is open
	}
	a.logger.Printf("%s %s %s %d %s", r.RemoteAddr, r.Method, r.URL.RequestURI(), rec.status, time.Since(start).Round(time.Microsecond))
}

// files serves the shared files and directory listings, or the login page
// without a session or the password.
func (a *app) files(w http.ResponseWriter, r *http.Request) {
	if !a.authorized(r) {
		a.loginPage(w, http.StatusUnauthorized, r.URL.RequestURI(), "")
		return
	}
	a.serveFiles(w, r)
}

// checkPassword reports whether pw is the password. It compares hashes in
// constant time, so the response time doesn't reveal the password length or
// how much of a guess was right.
//
// Passwords are checked one at a time, and a wrong one holds up the next
// check by failDelay, so however many requests are sent at once, guessing
// runs at one try per failDelay at most. The delay holds even if the client
// gives up on the request, which would otherwise tell it the guess was wrong
// without waiting. Waiting for a check ends early, and reports false, when
// ctx is done or the server shuts down.
func (a *app) checkPassword(ctx context.Context, pw string) bool {
	select {
	case a.checking <- struct{}{}:
	case <-ctx.Done():
		return false
	case <-a.done:
		return false
	}
	defer func() { <-a.checking }()

	got := sha256.Sum256([]byte(pw))
	if subtle.ConstantTimeCompare(got[:], a.password[:]) == 1 {
		return true
	}
	if a.failDelay > 0 {
		t := time.NewTimer(a.failDelay)
		defer t.Stop()
		select {
		case <-t.C:
		case <-a.done:
		}
	}
	return false
}

// authorized reports whether r has a live session, or the password via
// Basic Auth (with any user name).
func (a *app) authorized(r *http.Request) bool {
	if c, err := r.Cookie(a.cookie); err == nil && a.sessions.valid(c.Value) {
		return true
	}
	_, pw, ok := r.BasicAuth()
	return ok && a.checkPassword(r.Context(), pw)
}

// login handles the login form: the right password starts a session and
// redirects to the page that asked for it.
func (a *app) login(w http.ResponseWriter, r *http.Request) {
	// The server has no overall read timeout, as that would also cut off
	// the presence connections, so limit reading the form here.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(a.loginTimeout))
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginForm)
	if err := r.ParseForm(); err != nil {
		// The deadline stays: before replying, net/http reads what's left
		// of a short body, which would wait forever for a stalled client.
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// With the whole form read, lift the deadline: when it passes, net/http
	// ends the request, which could still be waiting in checkPassword.
	_ = rc.SetReadDeadline(time.Time{})
	next := localPath(r.PostForm.Get("next"))
	if !a.checkPassword(r.Context(), r.PostForm.Get("password")) {
		a.loginPage(w, http.StatusUnauthorized, next, "Wrong password, try again.")
		return
	}

	// No Expires or Max-Age: the cookie is dropped when the browser quits,
	// and the server ends the session once no page is open anyway.
	// Not Secure: the server only speaks plain HTTP, the browser would drop it.
	http.SetCookie(w, &http.Cookie{ // #nosec G124 -- see above
		Name:     a.cookie,
		Value:    a.sessions.create(),
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, next, http.StatusSeeOther) // #nosec G710 -- localPath keeps next on this server
}

// localPath returns next if it's a path on this server, and "/" otherwise,
// so the login form can't be used to redirect to another site.
//
// Browsers read "\" in a URL as "/" and drop tabs and newlines anywhere in
// it, so "/\evil.example" and "/\t/evil.example" both lead to
// //evil.example. http.Redirect passes a next with control characters
// through as is, as url.Parse rejects it, so those are refused outright.
// The paths servethis itself puts in next come from RequestURI, which is
// escaped and never has them.
func localPath(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") ||
		strings.ContainsFunc(next, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return "/"
	}
	return next
}

func (a *app) loginPage(w http.ResponseWriter, status int, next, errMsg string) {
	render(w, status, loginTmpl, struct{ Next, Error, LoginPath string }{next, errMsg, loginPath})
}

// alive keeps a server-sent events connection open for as long as the page
// that opened it, and the session alive with it. The page reloads (and so
// gets the login page) when the session has ended.
func (a *app) alive(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(a.cookie)
	if err != nil || !a.sessions.attach(c.Value) {
		http.Error(w, "session ended", http.StatusUnauthorized)
		return
	}
	defer a.sessions.detach(c.Value)

	w.Header().Set("Content-Type", "text/event-stream")
	rc := http.NewResponseController(w)
	ping := func() bool {
		_, err := fmt.Fprint(w, ": alive\n\n")
		return err == nil && rc.Flush() == nil
	}
	if !ping() {
		return
	}

	ticker := time.NewTicker(aliveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			// Past sessionMaxAge: the page reconnects, gets a 401 and reloads.
			if !a.sessions.valid(c.Value) || !ping() {
				return
			}
		case <-r.Context().Done(): // the page was closed or left
			return
		case <-a.done:
			return
		}
	}
}

// serveFiles serves the file or directory listing at the request path.
// Directories always get a listing (an index.html is listed, not served),
// because the listing is what keeps the session alive.
func (a *app) serveFiles(w http.ResponseWriter, r *http.Request) {
	name := path.Clean("/" + r.URL.Path)
	f, err := a.fsys.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			http.Error(w, "forbidden", http.StatusForbidden)
		} else {
			http.Error(w, "not found", http.StatusNotFound) // also for symlinks out of the directory
		}
		return
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	trailingSlash := strings.HasSuffix(r.URL.Path, "/")
	switch {
	case info.IsDir() && !trailingSlash:
		localRedirect(w, r, name+"/") // relative links in the listing need the "/"
	case info.IsDir():
		a.listing(w, name, f)
	case trailingSlash:
		localRedirect(w, r, name)
	default:
		// The shared files come from anywhere (e.g. ~/Downloads). Sandboxed,
		// an HTML or SVG file can't run scripts, and has an origin of its
		// own, so it can't read the other files with this browser's login.
		// PDFs, images, audio and video show the same as without it.
		w.Header().Set("Content-Security-Policy", "sandbox")
		// f is the *os.File itself, so ServeContent can use sendfile(2).
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	}
}

// localRedirect redirects to the path to on this server (slash-rooted, not
// escaped), keeping the query string. url.URL escapes the path, so a name
// with "?", "#" or "%" in it isn't read as the start of a query, a fragment
// or an escape.
func localRedirect(w http.ResponseWriter, r *http.Request, to string) {
	u := url.URL{Path: to, RawQuery: r.URL.RawQuery}
	w.Header().Set("Location", u.String())
	w.WriteHeader(http.StatusMovedPermanently)
}

type listingEntry struct {
	Name, Href, Size, Modified string
	IsDir                      bool
}

// listing renders the directory dir (a cleaned, slash-rooted path):
// directories first, then files, each sorted by name. Files open in a new
// tab, so this page stays open and keeps the session alive.
func (a *app) listing(w http.ResponseWriter, dir string, f http.File) {
	d, ok := f.(interface {
		ReadDir(int) ([]fs.DirEntry, error)
	})
	if !ok {
		http.Error(w, "can't list the directory", http.StatusInternalServerError)
		return
	}
	dirEntries, err := d.ReadDir(-1)
	if err != nil {
		http.Error(w, "can't list the directory", http.StatusInternalServerError)
		return
	}

	entries := make([]listingEntry, 0, len(dirEntries))
	for _, e := range dirEntries {
		info, err := e.Info()
		if err != nil {
			continue // removed since it was listed
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			name := strings.TrimPrefix(path.Join(dir, e.Name()), "/")
			if a.fsys.hidden(name) {
				continue // a link to a dotfile, e.g. notes.txt -> .env
			}
			// Show what the link points to, if it stays inside the root.
			if target, err := a.fsys.root.Stat(name); err == nil {
				info = target
			}
		}
		if special(info) {
			continue // a named pipe, socket or device: not served
		}
		entry := listingEntry{Name: e.Name(), IsDir: info.IsDir(), Modified: info.ModTime().Format("2006-01-02 15:04")}
		// url.URL escapes the name and adds "./" when it has a ":", which
		// would otherwise be read as a URL scheme.
		entry.Href = (&url.URL{Path: e.Name()}).String()
		if entry.IsDir {
			entry.Name += "/"
			entry.Href += "/"
		} else {
			entry.Size = humanSize(info.Size())
		}
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(x, y listingEntry) int {
		if x.IsDir != y.IsDir {
			if x.IsDir {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)), cmp.Compare(x.Name, y.Name))
	})

	render(w, http.StatusOK, listingTmpl, struct {
		Dir       string
		HasParent bool
		Entries   []listingEntry
		AlivePath string
	}{dir, dir != "/", entries, alivePath})
}

// humanSize formats n bytes like "512 B", "1.5 KB" or "12 MB".
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	// The thresholds compare the value as it will be printed, rounded, so
	// 1023.6 KB shows as "1.0 MB" rather than "1024 KB", and 9.96 KB as
	// "10 KB" rather than "10.0 KB".
	value, exp := float64(n)/unit, 0
	for math.Round(value) >= unit && exp < 4 {
		value /= unit
		exp++
	}
	format := "%.1f %cB"
	if math.Round(value*10) >= 100 {
		format = "%.0f %cB"
	}
	return fmt.Sprintf(format, value, "KMGTP"[exp])
}

// render executes tmpl into a buffer first, so a template error becomes a
// 500 instead of a half-written page.
func render(w http.ResponseWriter, status int, tmpl *template.Template, data any) {
	var b bytes.Buffer
	if err := tmpl.Execute(&b, data); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// Other sites can't show these pages in a frame, e.g. to trick a
	// click on the login form.
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	w.WriteHeader(status)
	_, _ = b.WriteTo(w)
}

// sessions tracks logged-in browsers and their open pages. A session is
// valid while at least one of its pages is open, and for grace after the
// last one closed (or after the login, until the first page opens), but
// never for longer than maxAge after the login.
type sessions struct {
	mu     sync.Mutex
	grace  time.Duration
	maxAge time.Duration
	m      map[string]*session
}

type session struct {
	created time.Time // the login
	pages   int       // open pages, i.e. presence connections
	since   time.Time // when pages last dropped to 0
}

func newSessions(grace, maxAge time.Duration) *sessions {
	return &sessions{grace: grace, maxAge: maxAge, m: make(map[string]*session)}
}

// create starts a session and returns its token, 128 random bits.
func (s *sessions) create() string {
	token := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	for t := range s.m {
		s.liveLocked(t) // drops the ended ones, so the map doesn't grow
	}
	now := time.Now()
	s.m[token] = &session{created: now, since: now}
	return token
}

// valid reports whether token belongs to a live session.
func (s *sessions) valid(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.liveLocked(token) != nil
}

// attach records a page opening in token's session, if it's live.
func (s *sessions) attach(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.liveLocked(token)
	if ss != nil {
		ss.pages++
	}
	return ss != nil
}

// detach records a page of token's session closing.
func (s *sessions) detach(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ss := s.m[token]; ss != nil {
		if ss.pages--; ss.pages == 0 {
			ss.since = time.Now()
		}
	}
}

// liveLocked returns token's session, or nil (deleting it) if it ended.
func (s *sessions) liveLocked(token string) *session {
	ss := s.m[token]
	if ss == nil {
		return nil
	}
	now := time.Now()
	if now.Sub(ss.created) >= s.maxAge || (ss.pages == 0 && now.Sub(ss.since) >= s.grace) {
		delete(s.m, token)
		return nil
	}
	return ss
}
