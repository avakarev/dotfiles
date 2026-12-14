// Command servethis serves the current directory over HTTP and opens it in
// the browser. It's meant for quick previews of static files.
//
// Usage:
//
//	servethis [-host addr] [-no-open] [port]
//
// port defaults to 8080; 0 picks a free one. Like the WEBrick one-liner it
// replaces, the server listens on all interfaces, so it is reachable from
// the local network; -host 127.0.0.1 keeps it on this machine. There is no
// authentication: whoever can reach the server can read every file under
// the directory, dotfiles included.
// Symlinks pointing outside the directory are not followed.
//
// Responses are sent with "Cache-Control: no-store", so a reload always
// shows the current files. Requests are logged to stderr. Ctrl-C stops the
// server, waiting a few seconds for running downloads; a second Ctrl-C
// exits right away.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	defaultHost = "0.0.0.0" // all interfaces (IPv6 too, where supported)
	defaultPort = 8080

	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

var (
	errUsage = errors.New("usage: servethis [-host addr] [-no-open] [port]")
	// errFlags means the flag package already reported the problem.
	errFlags = errors.New("invalid flags")
)

type config struct {
	host string
	port int
	open bool
	dir  string
}

func main() {
	cfg, err := parseArgs(os.Args[1:], os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return
	case errors.Is(err, errFlags):
		os.Exit(2)
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	if cfg.dir, err = os.Getwd(); err != nil {
		fmt.Fprintln(os.Stderr, "servethis:", err)
		os.Exit(1)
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
		if isUnspecified(cfg.host) {
			b.WriteString("warning: listening on all interfaces, anyone on your network can read these files\n")
		}
		_, _ = io.WriteString(os.Stderr, b.String())

		if cfg.open {
			openBrowser(urls[0])
		}
	}

	if err := serve(ctx, cfg, os.Stderr, ready); err != nil {
		fmt.Fprintln(os.Stderr, "servethis:", err)
		os.Exit(1)
	}
}

// parseArgs parses the command line. Flag errors and -h are reported to
// stderr by the flag package.
func parseArgs(args []string, stderr io.Writer) (config, error) {
	flags := flag.NewFlagSet("servethis", flag.ContinueOnError)
	flags.SetOutput(stderr)
	host := flags.String("host", defaultHost, "address to listen on (127.0.0.1 keeps it on this machine)")
	noOpen := flags.Bool("no-open", false, "don't open the browser")
	flags.Usage = func() {
		_, _ = fmt.Fprintln(flags.Output(), errUsage)
		flags.PrintDefaults()
	}

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return config{}, err
		}
		return config{}, fmt.Errorf("%w: %w", errFlags, err)
	}

	cfg := config{host: *host, port: defaultPort, open: !*noOpen}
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

// serve serves cfg.dir until ctx is done. ready is called with the port
// (which matters when cfg.port is 0) once the server accepts connections.
func serve(ctx context.Context, cfg config, logw io.Writer, ready func(port int)) error {
	// os.Root keeps requests (and symlinks) from escaping the directory.
	root, err := os.OpenRoot(cfg.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	ln, err := net.Listen("tcp", net.JoinHostPort(cfg.host, strconv.Itoa(cfg.port)))
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           handler(root.FS(), log.New(logw, "", log.LstdFlags)),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()

	ready(ln.Addr().(*net.TCPAddr).Port)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// handler serves files from fsys without caching and logs every request.
func handler(fsys fs.FS, logger *log.Logger) http.Handler {
	files := http.FileServerFS(fsys)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		rec.Header().Set("Cache-Control", "no-store")
		files.ServeHTTP(rec, r)
		logger.Printf("%s %s %d %s", r.Method, r.URL.RequestURI(), rec.status, time.Since(start).Round(time.Microsecond))
	})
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

// ReadFrom passes io.Copy through to the underlying writer. The file server
// copies file contents with io.CopyN, and net/http's writer implements
// io.ReaderFrom to send files with sendfile(2); without this method the
// wrapper would hide it and every file would be copied through a buffer.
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
