// fpvt2gfpv publishes an FPVTrackside event on GFPV Link (https://link.gfpv.fr).
//
// It runs on any computer that can reach FPVTrackside's web server: it polls
// GET /api/v1/meeting and pushes a GFPV Link snapshot whenever something changed.
// FPVTrackside needs no plugin and no configuration besides its web server.
//
// Settings, start/stop, status and what is published are on a local web page
// (http://localhost:8099 by default), opened in the browser on start.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"fpvt2gfpv/internal/app"
)

var version = "0.2.0" // set by scripts/release.sh

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fpvt2gfpv:", err)
		if runtime.GOOS == "windows" {
			// Started by double-click: keep the window open long enough to read.
			time.Sleep(10 * time.Second)
		}
		os.Exit(1)
	}
}

func run() error {
	fs := flag.NewFlagSet("fpvt2gfpv", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:8099", "`address` of the control page")
	dataDir := fs.String("data", defaultDataDir(), "`directory` for settings and published ids")
	noBrowser := fs.Bool("no-browser", false, "don't open the control page in the browser")
	showVersion := fs.Bool("version", false, "print the version and exit")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "fpvt2gfpv %s: publish an FPVTrackside event on GFPV Link.\n\n"+
			"Start it and set it up on the page it opens.\n\nOptions:\n", version)
		fs.PrintDefaults()
	}
	if err := fs.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Println(version)
		return nil
	}

	pageURL := "http://" + pageHost(*listen) + "/"
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		if !isAddrInUse(err) {
			return err
		}
		// Probably already running (double-clicked twice): show that one, but
		// only if it is the same setup. Handing over to an instance with other
		// settings would let this start change that one's settings.
		other, err := runningDataDir(pageURL)
		if err != nil {
			return fmt.Errorf("%s is taken by another program (%v); choose another port with -listen", *listen, err)
		}
		if !sameDir(other, *dataDir) {
			return fmt.Errorf("another fpvt2gfpv is already on %s with settings in %s (not %s); stop it, or start this one with another -listen port",
				pageURL, other, *dataDir)
		}
		fmt.Printf("fpvt2gfpv is already running: %s\n", pageURL)
		if !*noBrowser {
			openBrowser(pageURL)
		}
		return nil
	}

	svc, err := app.NewService(*dataDir, version, os.Stderr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           app.Handler(svc, ln.Addr().String()),
		ReadHeaderTimeout: 10 * time.Second,
	}
	fmt.Printf("fpvt2gfpv %s: control page on %s (Ctrl+C to quit)\n", version, pageURL)
	if !*noBrowser {
		openBrowser(pageURL)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		svc.Close()
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	srv.Shutdown(shutdown)
	svc.Close()
	return nil
}

func defaultDataDir() string {
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "fpvt2gfpv")
	}
	return "fpvt2gfpv-data"
}

// pageHost: 127.0.0.1:8099 → localhost:8099, which is what the page guard accepts.
func pageHost(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	if host == "" || host == "0.0.0.0" || host == "::" || host == "127.0.0.1" || host == "::1" {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}

// runningDataDir asks the fpvt2gfpv on pageURL where its settings are.
func runningDataDir(pageURL string) (string, error) {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(pageURL + "api/status")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var st struct {
		DataDir string `json:"data_dir"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil || st.DataDir == "" {
		return "", errors.New("it is not fpvt2gfpv")
	}
	return st.DataDir, nil
}

func sameDir(a, b string) bool {
	pa, err1 := filepath.Abs(a)
	pb, err2 := filepath.Abs(b)
	return err1 == nil && err2 == nil && filepath.Clean(pa) == filepath.Clean(pb)
}

func isAddrInUse(err error) bool {
	return errors.Is(err, syscall.EADDRINUSE) || (runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(10048)))
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err == nil {
		go cmd.Wait()
	}
}
