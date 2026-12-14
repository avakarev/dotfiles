package main

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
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
	// aliveInterval is how often an open page's connection gets a comment
	// line, so a dead connection is noticed even if the client vanished.
	aliveInterval = 30 * time.Second
	// loginFailDelay slows down guessing the password.
	loginFailDelay = time.Second
	maxLoginForm   = 4 << 10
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
// servethis page in that browser is closed, however long it was open.
// Clients like curl can send the password with Basic Auth instead.
type app struct {
	fsys      rootFS
	password  [sha256.Size]byte // SHA-256 of the password
	cookie    string            // session cookie name
	sessions  *sessions
	logger    *log.Logger
	failDelay time.Duration

	done      chan struct{} // closed on shutdown, ends the presence connections
	closeOnce sync.Once
}

// newApp returns the handler for fsys. cookie names the session cookie;
// browsers don't separate cookies by port, so it should include the port.
func newApp(fsys rootFS, password, cookie string, logger *log.Logger) *app {
	return &app{
		fsys:      fsys,
		password:  sha256.Sum256([]byte(password)),
		cookie:    cookie,
		sessions:  newSessions(time.Now, sessionGrace),
		logger:    logger,
		failDelay: loginFailDelay,
		done:      make(chan struct{}),
	}
}

// close ends the presence connections, so a server shutdown doesn't wait
// for pages that stay open.
func (a *app) close() { a.closeOnce.Do(func() { close(a.done) }) }

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	rec.Header().Set("Cache-Control", "no-store")

	switch {
	case r.URL.Path == alivePath:
		a.alive(rec, r) // not logged: it lasts as long as the page is open
		return
	case r.URL.Path == loginPath:
		a.login(rec, r)
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		rec.Header().Set("Allow", "GET, HEAD")
		http.Error(rec, "method not allowed", http.StatusMethodNotAllowed)
	case !a.authorized(r):
		a.loginPage(rec, http.StatusUnauthorized, r.URL.RequestURI(), "")
	default:
		a.serveFiles(rec, r)
	}

	a.logger.Printf("%s %s %s %d %s", r.RemoteAddr, r.Method, r.URL.RequestURI(), rec.status, time.Since(start).Round(time.Microsecond))
}

// checkPassword compares hashes in constant time, so the response time
// doesn't reveal the password length or how much of a guess was right.
func (a *app) checkPassword(pw string) bool {
	got := sha256.Sum256([]byte(pw))
	return subtle.ConstantTimeCompare(got[:], a.password[:]) == 1
}

// authorized reports whether r has a live session, or the password via
// Basic Auth (with any user name).
func (a *app) authorized(r *http.Request) bool {
	if _, pw, ok := r.BasicAuth(); ok && a.checkPassword(pw) {
		return true
	}
	c, err := r.Cookie(a.cookie)
	return err == nil && a.sessions.valid(c.Value)
}

// login handles the login form: the right password starts a session and
// redirects to the page that asked for it.
func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		a.loginPage(w, http.StatusOK, "/", "")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxLoginForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	next := localPath(r.PostForm.Get("next"))
	if !a.checkPassword(r.PostForm.Get("password")) {
		time.Sleep(a.failDelay)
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
func localPath(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	return next
}

func (a *app) loginPage(w http.ResponseWriter, status int, next, errMsg string) {
	render(w, status, loginTmpl, struct{ Next, Error string }{next, errMsg})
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
			if !ping() {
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
		localRedirect(w, r, path.Base(name)+"/") // relative links in the listing need the "/"
	case info.IsDir():
		a.listing(w, name, f)
	case trailingSlash:
		localRedirect(w, r, "../"+path.Base(name))
	default:
		// f is the *os.File itself, so ServeContent can use sendfile(2).
		http.ServeContent(w, r, info.Name(), info.ModTime(), f)
	}
}

// localRedirect redirects to a path relative to the current one, keeping
// the query string, like http.FileServer does.
func localRedirect(w http.ResponseWriter, r *http.Request, to string) {
	if q := r.URL.RawQuery; q != "" {
		to += "?" + q
	}
	w.Header().Set("Location", to)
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
			// Show what the link points to, if it stays inside the root.
			if target, err := a.fsys.root.Stat(strings.TrimPrefix(path.Join(dir, e.Name()), "/")); err == nil {
				info = target
			}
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
	value, exp := float64(n)/unit, 0
	for value >= unit && exp < 4 {
		value /= unit
		exp++
	}
	format := "%.1f %cB"
	if value >= 10 {
		format = "%.0f %cB"
	}
	return fmt.Sprintf(format, value, "KMGTP"[exp])
}

// render executes tmpl into a buffer first, so a template error becomes a
// 500 instead of a half-written page.
func render(w http.ResponseWriter, status int, tmpl *template.Template, data any) {
	var b strings.Builder
	if err := tmpl.Execute(&b, data); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, b.String())
}

// sessions tracks logged-in browsers and their open pages. A session is
// valid while at least one of its pages is open, and for grace after the
// last one closed (or after the login, until the first page opens).
type sessions struct {
	mu    sync.Mutex
	now   func() time.Time
	grace time.Duration
	m     map[string]*session
}

type session struct {
	pages int       // open pages, i.e. presence connections
	since time.Time // when pages last dropped to 0
}

func newSessions(now func() time.Time, grace time.Duration) *sessions {
	return &sessions{now: now, grace: grace, m: make(map[string]*session)}
}

// create starts a session and returns its token, 128 random bits.
func (s *sessions) create() string {
	token := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	for t := range s.m {
		s.liveLocked(t) // drops the ended ones, so the map doesn't grow
	}
	s.m[token] = &session{since: s.now()}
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
			ss.since = s.now()
		}
	}
}

// liveLocked returns token's session, or nil (deleting it) if it ended.
func (s *sessions) liveLocked(token string) *session {
	ss := s.m[token]
	if ss == nil {
		return nil
	}
	if ss.pages == 0 && s.now().Sub(ss.since) >= s.grace {
		delete(s.m, token)
		return nil
	}
	return ss
}
