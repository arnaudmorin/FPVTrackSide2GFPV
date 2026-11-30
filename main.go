// fpvt2gfpv publishes an FPVTrackside event on GFPV Link (https://link.gfpv.fr).
//
// It runs on any computer that can reach FPVTrackside's web server: it polls
// GET /api/v1/meeting and pushes a GFPV Link snapshot whenever something changed.
// FPVTrackside needs no plugin and no configuration besides its web server.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"fpvt2gfpv/internal/bridge"
	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
)

var version = "0.1.0" // set by scripts/release.sh

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fpvt2gfpv:", err)
		os.Exit(1)
	}
}

func run() error {
	fs := flag.NewFlagSet("fpvt2gfpv", flag.ContinueOnError)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), `fpvt2gfpv %s: publish an FPVTrackside event on GFPV Link.

Usage:
  fpvt2gfpv -fpvt http://<fpvtrackside-laptop>:8080 -event <event-id> [-token <push-token>]

The push token can also come from the GFPV_TOKEN environment variable
(better: it then doesn't show in the process list).

Options:
`, version)
		fs.PrintDefaults()
	}
	fpvtURL := fs.String("fpvt", envOr("FPVT_URL", "http://localhost:8080"), "FPVTrackside web server `URL` (env FPVT_URL)")
	server := fs.String("server", envOr("GFPV_SERVER", "https://link.gfpv.fr"), "GFPV Link server `URL` (env GFPV_SERVER)")
	event := fs.String("event", os.Getenv("GFPV_EVENT"), "GFPV Link event `ID` (slug) from the admin (env GFPV_EVENT)")
	token := fs.String("token", "", "push `token` from the admin (env GFPV_TOKEN)")
	interval := fs.Duration("interval", 3*time.Second, "how often to read FPVTrackside")
	names := fs.Bool("names", false, "also publish pilots' first and last names (default: callsigns only)")
	state := fs.String("state", "", "`file` keeping the published ids (default fpvt2gfpv-<event>.json)")
	rebind := fs.Bool("rebind", false, "publish the event open in FPVTrackside even if this race day was showing another one")
	once := fs.Bool("once", false, "read and publish once, then exit")
	dryRun := fs.Bool("dry-run", false, "print the snapshot JSON instead of publishing it (no token needed)")
	showVersion := fs.Bool("version", false, "print the version and exit")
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
	if *token == "" {
		*token = os.Getenv("GFPV_TOKEN")
	}
	*event = strings.TrimSpace(*event)
	if !*dryRun {
		if *event == "" || *token == "" {
			fs.Usage()
			return errors.New("-event and a push token (-token or GFPV_TOKEN) are required")
		}
	}
	if *interval < time.Second {
		return errors.New("-interval must be at least 1s")
	}
	if *state == "" {
		name := *event
		if name == "" {
			name = "dry-run"
		}
		*state = "fpvt2gfpv-" + regexp.MustCompile(`[^A-Za-z0-9_-]+`).ReplaceAllString(name, "_") + ".json"
	}

	ids, err := bridge.LoadIDs(*state)
	if err != nil {
		return err
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)
	r := &bridge.Runner{
		FPVT:     fpvt.NewClient(*fpvtURL),
		IDs:      ids,
		Options:  bridge.Options{PublishNames: *names, PluginVersion: "fpvt2gfpv " + version},
		Interval: *interval,
		Rebind:   *rebind,
		Log:      logger,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *dryRun {
		r.DryRun = func(s *gfpv.Snapshot) error {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(s)
		}
	} else {
		r.GFPV = gfpv.NewClient(*server, *event, *token)
		if err := r.GFPV.Health(ctx); err != nil {
			return err
		}
	}

	if *once {
		return r.Step(ctx)
	}
	logger.Printf("fpvt2gfpv %s: reading %s every %s, publishing to %s/e/%s",
		version, *fpvtURL, *interval, strings.TrimRight(*server, "/"), *event)
	return r.Run(ctx)
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
