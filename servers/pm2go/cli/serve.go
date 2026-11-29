package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rpsoftech/golang-servers/servers/pm2go/common"
)

// hiddenServeCmd is the subcommand the daemon runs as the child of `serve`.
// It is not listed in the usage text.
const hiddenServeCmd = "__serve"

// selfExe returns the pm2go binary to run as the serve child. Tests replace it.
var selfExe = os.Executable

// cmdServe starts a static file server as a managed app. The child is pm2go
// itself in the hidden serve mode, so it shows in ls and restarts and logs
// like any process.
func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	spa := fs.Bool("spa", false, "answer unknown paths with index.html")
	name := fs.String("name", "", "process name (default static-server-<port>)")
	host := fs.String("host", "127.0.0.1", "address to bind")
	pos, _, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return errors.New("usage: serve <dir> [port] [--spa] [--name N] [--host ADDR]")
	}
	port := 8080
	if len(pos) == 2 {
		if port, err = parsePort(pos[1]); err != nil {
			return err
		}
	}
	dir, err := filepath.Abs(pos[0])
	if err != nil {
		return err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a directory", pos[0])
	}
	exe, err := selfExe()
	if err != nil {
		return err
	}
	cfg := serveConfig(exe, dir, *host, port, *spa, *name)
	if err := call(common.MethodStart, common.StartParams{Config: cfg, CLIEnv: os.Environ()}, nil); err != nil {
		return fmt.Errorf("%s: %w", cfg.Name, err)
	}
	fmt.Printf("serving %s on http://%s\n", dir, net.JoinHostPort(*host, strconv.Itoa(port)))
	return cmdList(false)
}

func parsePort(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, fmt.Errorf("bad port %q (1 to 65535)", s)
	}
	return n, nil
}

// serveConfig is the app config of a static server child.
func serveConfig(exe, dir, host string, port int, spa bool, name string) common.AppConfig {
	if name == "" {
		name = "static-server-" + strconv.Itoa(port)
	}
	args := []string{hiddenServeCmd, "--dir", dir, "--host", host, "--port", strconv.Itoa(port)}
	if spa {
		args = append(args, "--spa")
	}
	return common.AppConfig{Name: name, Script: exe, Args: args, Cwd: dir}
}

// cmdServeRun is the hidden serve mode: serve a directory until SIGINT or SIGTERM.
func cmdServeRun(args []string) error {
	fs := flag.NewFlagSet(hiddenServeCmd, flag.ContinueOnError)
	dir := fs.String("dir", "", "directory to serve")
	host := fs.String("host", "127.0.0.1", "address to bind")
	port := fs.Int("port", 8080, "port")
	spa := fs.Bool("spa", false, "single page app fallback")
	if _, _, err := parseInterspersed(fs, args); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(*host, strconv.Itoa(*port)))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Printf("serving %s on http://%s\n", *dir, ln.Addr())
	return serveDir(ctx, ln, *dir, *spa)
}

// serveDir serves dir on ln until ctx ends. Files are opened through an
// os.Root, so symbolic links cannot lead out of the directory.
func serveDir(ctx context.Context, ln net.Listener, dir string, spa bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		ln.Close()
		return err
	}
	defer root.Close()
	srv := &http.Server{
		Handler:           staticHandler(root.FS(), spa),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(sctx)
	return nil
}

// staticHandler serves files from fsys. It answers only GET and HEAD, hides
// dotfiles (except .well-known), never lists a directory (it serves its
// index.html or answers 404) and rejects any ".." path segment. With spa set,
// a path that is not found is answered with the root index.html.
func staticHandler(fsys fs.FS, spa bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name, status := cleanServePath(r.URL.Path)
		if status != 0 {
			http.Error(w, http.StatusText(status), status)
			return
		}
		st, err := fs.Stat(fsys, name)
		if err == nil && st.IsDir() {
			if !strings.HasSuffix(r.URL.Path, "/") {
				http.Redirect(w, r, r.URL.Path+"/", http.StatusMovedPermanently)
				return
			}
			name = path.Join(name, "index.html")
			st, err = fs.Stat(fsys, name)
		}
		if err != nil || st.IsDir() {
			if !spa {
				http.NotFound(w, r)
				return
			}
			name = "index.html"
		}
		sendFile(w, r, fsys, name)
	})
}

// cleanServePath validates a request path and returns it as a name inside the
// served directory. status is non-zero when the request must be refused.
func cleanServePath(p string) (name string, status int) {
	if strings.ContainsAny(p, "\x00\\") {
		return "", http.StatusBadRequest
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", http.StatusBadRequest
		}
		if strings.HasPrefix(seg, ".") && seg != "" && seg != "." && seg != ".well-known" {
			return "", http.StatusNotFound
		}
	}
	name = strings.TrimPrefix(path.Clean("/"+p), "/")
	if name == "" {
		name = "."
	}
	return name, 0
}

// sendFile writes one file, or a 404 when it cannot be opened.
func sendFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name string) {
	f, err := fsys.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	rs, ok := f.(io.ReadSeeker)
	if !ok {
		http.Error(w, "cannot serve this file", http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, st.Name(), st.ModTime(), rs)
}
