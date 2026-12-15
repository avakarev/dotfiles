// Command servethis serves the current directory over HTTP, to share files
// with another computer on the same network, and opens it in the browser.
//
// It is meant for quickly handing files to another computer on a trusted
// network, like the Wi-Fi at home: a very lightweight take on miniserve,
// with no TLS, uploads or configuration. It isn't meant for untrusted
// networks or the internet.
//
// Usage:
//
//	servethis [-host addr] [-dotfiles] [-no-open] [port]
//
// port defaults to 8080; 0 picks a free one. The server listens on all
// interfaces, so files can be shared with another computer on the same
// network by IP address and port; -host 127.0.0.1 keeps it on this machine.
//
// On start it asks for a password (or reads one line from stdin when that
// isn't a terminal). Browsers get a login page asking for it. The login
// lasts while a servethis page is open in that browser, and ends shortly
// after the last one is closed, or 12 hours after the login. Directories
// always show a listing (an index.html is listed rather than served), whose
// files open in a new tab so the listing stays open. curl and other clients
// can send the password with Basic Auth instead: `curl -u :password URL`.
// A wrong password holds up the next try for a second, whoever sends it.
//
// The connection isn't encrypted, so the password, the session cookie and
// the files can be read by anyone who can watch the network traffic. And
// as browsers send cookies to every port of a host, the session cookie also
// goes to other servers running on this machine.
//
// Files are served sandboxed: an HTML or SVG file shows as a static page,
// without running scripts, and its images and styles from the share don't
// load. That way a page that ended up in the shared directory can't read
// the other files with the browser's login.
//
// Files and directories whose name starts with "." (.git, .env, .ssh) are
// hidden: they get a 404 and are left out of directory listings, and so are
// symlinks to them. -dotfiles serves them too. Symlinks pointing outside the
// directory are not followed. Only regular files and directories are
// served: named pipes, sockets and devices get a 404 and aren't listed.
//
// Responses are sent with "Cache-Control: no-store", so a reload always
// shows the current files. Requests are logged to stderr. Ctrl-C stops the
// server, waiting a few seconds for running downloads; a second Ctrl-C
// exits right away.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/avakarev/dotfiles/src/go/internal/cli"
)

const (
	defaultHost = "0.0.0.0" // all interfaces (IPv6 too, where supported)
	defaultPort = 8080

	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute // closes idle keep-alive connections
)

// shutdownTimeout is how long a stop waits for running downloads before
// cutting them off. A variable, so tests don't have to wait as long.
var shutdownTimeout = 5 * time.Second

var (
	errUsage      = cli.Usage("servethis [-host addr] [-dotfiles] [-no-open] [port]")
	errNoPassword = errors.New("a password is required")
)

type config struct {
	host     string
	port     int
	open     bool
	dotfiles bool
	dir      string
	password string
}

func main() { cli.Exit("servethis", run(os.Args[1:])) }

func run(args []string) error {
	cfg, err := parseArgs(args, os.Stderr)
	if err != nil {
		return err
	}
	if cfg.dir, err = os.Getwd(); err != nil {
		return err
	}
	if cfg.password, err = readPassword(os.Stdin, os.Stderr); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Restore the default signal handling once the first signal arrives, so
	// a second Ctrl-C exits right away instead of waiting for the shutdown.
	context.AfterFunc(ctx, stop)

	home, _ := os.UserHomeDir() // without a home dir the path is shown as is
	ready := func(port int) {
		var b strings.Builder
		fmt.Fprintf(&b, "Serving %s (Ctrl-C to stop)\n", tildePath(cfg.dir, home))
		urls := serverURLs(cfg.host, port, localIPv4s())
		for _, u := range urls {
			fmt.Fprintf(&b, "  %s\n", u)
		}
		b.WriteString("Open it and enter the password (curl: -u :password)\n")
		if isUnspecified(cfg.host) {
			b.WriteString("warning: reachable from your network, and traffic (password included) isn't encrypted\n")
		}
		_, _ = io.WriteString(os.Stderr, b.String())

		if cfg.open {
			openBrowser(urls[0])
		}
	}

	return serve(ctx, cfg, os.Stderr, ready)
}

// parseArgs parses the command line. Flag errors and -h are reported to
// stderr by the flag package.
func parseArgs(args []string, stderr io.Writer) (config, error) {
	flags := cli.FlagSet("servethis", stderr, errUsage)
	host := flags.String("host", defaultHost, "address to listen on (127.0.0.1 keeps it on this machine)")
	dotfiles := flags.Bool("dotfiles", false, `serve files and directories starting with "." too`)
	noOpen := flags.Bool("no-open", false, "don't open the browser")
	if err := cli.Parse(flags, args); err != nil {
		return config{}, err
	}

	cfg := config{host: *host, port: defaultPort, open: !*noOpen, dotfiles: *dotfiles}
	switch flags.NArg() {
	case 0:
	case 1:
		port, err := strconv.Atoi(flags.Arg(0))
		if err != nil || port < 0 || port > 65535 {
			return config{}, fmt.Errorf("invalid port %q\n%w", flags.Arg(0), errUsage)
		}
		cfg.port = port
	default:
		return config{}, errUsage
	}

	return cfg, nil
}

// readPassword asks for the password on a terminal without echoing it, or
// reads the first line of stdin when it isn't a terminal (`echo pw |
// servethis`). Only the line ending is removed, other whitespace counts.
func readPassword(stdin *os.File, stderr io.Writer) (string, error) {
	var (
		line string
		err  error
	)
	if fd := int(stdin.Fd()); term.IsTerminal(fd) { // #nosec G115 -- a file descriptor fits in an int
		line, err = promptPassword(fd, stderr)
	} else {
		line, err = bufio.NewReader(stdin).ReadString('\n')
		if errors.Is(err, io.EOF) {
			err = nil // a last line without a newline is fine
		}
	}
	if err != nil {
		return "", fmt.Errorf("reading the password: %w", err)
	}
	if line = strings.TrimRight(line, "\r\n"); line == "" {
		return "", errNoPassword
	}
	return line, nil
}

// promptPassword reads a password from the terminal fd without echoing it.
// term.ReadPassword turns echo back on when it returns, but Ctrl-C at the
// prompt would kill the process first and leave the terminal without echo,
// so restore it on Ctrl-C too.
func promptPassword(fd int, stderr io.Writer) (string, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	sigc := make(chan os.Signal, 1)
	signal.Notify(sigc, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigc)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-sigc:
			_ = term.Restore(fd, state)
			_, _ = fmt.Fprintln(stderr)
			os.Exit(130)
		case <-done:
		}
	}()

	_, _ = fmt.Fprint(stderr, "Password for this share: ")
	pw, err := term.ReadPassword(fd)
	_, _ = fmt.Fprintln(stderr)
	return string(pw), err
}

// serve serves cfg.dir until ctx is done. ready is called with the port
// (which matters when cfg.port is 0) once the server accepts connections.
func serve(ctx context.Context, cfg config, logw io.Writer, ready func(port int)) error {
	if cfg.password == "" {
		return errNoPassword
	}
	root, err := os.OpenRoot(cfg.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port)))
	if err != nil {
		return err
	}

	port := ln.Addr().(*net.TCPAddr).Port
	app := newApp(rootFS{root: root, dotfiles: cfg.dotfiles}, cfg.password,
		"servethis-"+strconv.Itoa(port), log.New(logw, "", log.LstdFlags))
	srv := &http.Server{
		Handler:           app,
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
	}
	srv.RegisterOnShutdown(app.close)

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	ready(port)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	// Shutdown leaves the connections it waited for open; stopping is what
	// was asked for, so close them, and say why the downloads broke off.
	app.logger.Printf("stopped, cutting off downloads still running after %v", shutdownTimeout)
	_ = srv.Close()
	return nil
}

// rootFS opens the files of an os.Root, which keeps requests (and
// symlinks) from escaping the directory. Unlike http.FileServerFS, which
// wraps every file in an adapter, it hands out the *os.File itself, so
// net/http can send file contents with sendfile(2).
//
// Unless dotfiles is set, names starting with "." are hidden: opening one
// fails as not found, and directory listings leave them out.
type rootFS struct {
	root     *os.Root
	dotfiles bool
}

func (r rootFS) Open(name string) (http.File, error) {
	// name is a URL path such as "/a/b"; os.Root wants "a/b".
	name = strings.TrimPrefix(path.Clean("/"+name), "/")
	if name == "" {
		name = "."
	}
	notExist := &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	if r.hidden(name) {
		return nil, notExist
	}

	// Only regular files and directories are opened. Opening a named pipe
	// blocks until something writes to it, and opening a device can have
	// side effects. Stat (which follows symlinks, inside the root) keeps
	// them from being opened at all; O_NONBLOCK keeps a file replaced by a
	// pipe right after the Stat from blocking. It has no effect on regular
	// files and directories.
	info, err := r.root.Stat(name)
	if err == nil && special(info) {
		return nil, notExist
	}
	var f *os.File
	if err == nil {
		f, err = r.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	}
	if errors.Is(err, syscall.ENOTDIR) {
		return nil, notExist // a path through a file, e.g. "notes.txt/x"
	}
	if err != nil {
		return nil, err
	}

	if info, err = f.Stat(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if special(info) {
		_ = f.Close()
		return nil, notExist
	}
	if info.IsDir() && !r.dotfiles {
		return noDotDir{f}, nil
	}
	return f, nil
}

// special reports whether info is a named pipe, socket or device: anything
// but a regular file, directory or symlink. servethis doesn't serve them.
func special(info fs.FileInfo) bool {
	return info.Mode().Type()&^(fs.ModeDir|fs.ModeSymlink) != 0
}

// maxLinks is how many symlinks hidden follows in one path, like the
// kernel's limit; more is a loop, and opening the path fails anyway.
const maxLinks = 40

// hidden reports whether name, a slash-separated path in the root, is
// hidden: unless dotfiles is set, that's when it has an element starting
// with ".", also after following symlinks, so a link like notes.txt -> .env
// or repo -> .git is as hidden as its target. Paths that can't be resolved
// (missing, a link loop, a link out of the root) aren't hidden, since
// os.Root fails to open them anyway.
func (r rootFS) hidden(name string) bool {
	if r.dotfiles {
		return false
	}
	if hasDotName(name) {
		return true
	}

	var resolved []string            // elements resolved so far
	todo := strings.Split(name, "/") // elements still to resolve
	for links := 0; len(todo) > 0; {
		elem := todo[0]
		todo = todo[1:]
		switch {
		case elem == "" || elem == ".":
			continue
		case elem == "..":
			if len(resolved) == 0 {
				return false // out of the root
			}
			resolved = resolved[:len(resolved)-1]
			continue
		case strings.HasPrefix(elem, "."):
			return true
		}

		resolved = append(resolved, elem)
		p := strings.Join(resolved, "/")
		info, err := r.root.Lstat(p)
		if err != nil {
			return false
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if links++; links > maxLinks {
			return false
		}
		target, err := r.root.Readlink(p)
		if err != nil {
			return false
		}
		target = filepath.ToSlash(target)
		if path.IsAbs(target) {
			return false // os.Root doesn't follow absolute links
		}
		// The target is relative to the link's directory.
		resolved = resolved[:len(resolved)-1]
		todo = append(strings.Split(target, "/"), todo...)
	}
	return false
}

// hasDotName reports whether any element of the slash-separated path starts
// with ".", e.g. ".env" or "src/.git/config". The root itself is ".".
func hasDotName(name string) bool {
	for elem := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(elem, ".") && elem != "." {
			return true
		}
	}
	return false
}

// noDotDir is a directory whose listing leaves out names starting with ".".
type noDotDir struct{ *os.File }

func (d noDotDir) ReadDir(n int) ([]fs.DirEntry, error) {
	return readVisible(n, d.File.ReadDir, fs.DirEntry.Name)
}

func (d noDotDir) Readdir(n int) ([]fs.FileInfo, error) {
	return readVisible(n, d.File.Readdir, fs.FileInfo.Name)
}

// readVisible calls read and drops the entries starting with ".". With n > 0
// it reads on until something is left, since an empty result without an
// error would break the ReadDir contract.
func readVisible[T any](n int, read func(int) ([]T, error), name func(T) string) ([]T, error) {
	for {
		list, err := read(n)
		list = slices.DeleteFunc(list, func(e T) bool { return strings.HasPrefix(name(e), ".") })
		if len(list) > 0 || err != nil || n <= 0 {
			return list, err
		}
	}
}

// statusRecorder remembers the status code written to the response.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// ReadFrom passes io.Copy through to the underlying writer. ServeContent
// copies file contents with io.CopyN, and net/http's writer implements
// io.ReaderFrom to send an *os.File (see rootFS) with sendfile(2); without
// this method the wrapper would hide it and every file would be copied
// through a buffer.
func (r *statusRecorder) ReadFrom(src io.Reader) (int64, error) {
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(r.ResponseWriter, src)
}

// serverURLs returns the URLs the server listening on host:port is
// reachable at, the first one being the one to open in the browser. For a
// specific host that's just host:port. When listening on all interfaces it's
// every IPv4 address in ips, loopback first; link-local addresses are
// skipped since they rarely work in a browser.
func serverURLs(host string, port int, ips []net.IP) []string {
	url := func(h string) string {
		return "http://" + net.JoinHostPort(h, strconv.Itoa(port)) + "/"
	}
	if !isUnspecified(host) {
		return []string{url(host)}
	}

	var loopback, other []string
	seen := make(map[string]bool)
	for _, ip := range ips {
		ip4 := ip.To4()
		if ip4 == nil || ip4.IsLinkLocalUnicast() || ip4.IsUnspecified() || seen[ip4.String()] {
			continue
		}
		seen[ip4.String()] = true
		if ip4.IsLoopback() {
			loopback = append(loopback, url(ip4.String()))
		} else {
			other = append(other, url(ip4.String()))
		}
	}
	if urls := append(loopback, other...); len(urls) > 0 {
		return urls
	}
	return []string{url("localhost")}
}

// localIPv4s returns the IPv4 addresses of the network interfaces that are
// up. Errors just mean fewer addresses to show.
func localIPv4s() []net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var ips []net.IP
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok && ipnet.IP.To4() != nil {
				ips = append(ips, ipnet.IP)
			}
		}
	}
	return ips
}

// tildePath shows path relative to home as ~/..., so the output can be
// shared without revealing the user name.
func tildePath(path, home string) string {
	if home == "" || home == string(filepath.Separator) {
		return path
	}
	if path == home {
		return "~"
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~" + string(filepath.Separator) + rest
	}
	return path
}

func isUnspecified(host string) bool {
	if host == "" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsUnspecified()
}

// openCommand returns the command that opens url in the browser, or nil
// when there is no browser to open (e.g. a headless Linux server).
func openCommand(goos string, getenv func(string) string, lookPath func(string) (string, error), url string) []string {
	switch goos {
	case "darwin":
		return []string{"open", url}
	case "windows":
		return nil
	default: // Linux and the BSDs
		if getenv("DISPLAY") == "" && getenv("WAYLAND_DISPLAY") == "" {
			return nil
		}
		if _, err := lookPath("xdg-open"); err != nil {
			return nil
		}
		return []string{"xdg-open", url}
	}
}

// openBrowser opens url in the browser, if there is one. Failing to do so
// is not fatal: the URL has already been printed.
func openBrowser(url string) {
	args := openCommand(runtime.GOOS, os.Getenv, exec.LookPath, url)
	if args == nil {
		return
	}
	cmd := exec.Command(args[0], args[1:]...) // #nosec G204 -- fixed command, the URL is built by us
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "servethis: can't open the browser:", err)
		return
	}
	go func() { _ = cmd.Wait() }()
}
