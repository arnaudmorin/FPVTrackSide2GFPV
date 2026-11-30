// fpvt-sim imitates FPVTrackside's REST API with a race day that runs by itself,
// to try fpvt2gfpv without a race laptop. Point the bridge at it as the
// FPVTrackside address (localhost:8080 by default).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"fpvt2gfpv/internal/sim"
)

func main() {
	fs := flag.NewFlagSet("fpvt-sim", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8080", "`address` to serve the FPVTrackside API on")
	pilots := fs.Int("pilots", 12, "number of pilots (4-32)")
	speed := fs.Float64("speed", 1, "simulated seconds per real second (e.g. 5 to run a race day 5x faster)")
	seed := fs.Int64("seed", 0, "random seed for a repeatable race day (0 = a new one each time)")
	loop := fs.Bool("loop", false, "start a new event 30 s (simulated) after the finals")
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "fpvt-sim: a simulated FPVTrackside race day on GET /api/v1/meeting.\n\nOptions:\n")
		fs.PrintDefaults()
	}
	fs.Parse(os.Args[1:])
	if *seed == 0 {
		*seed = time.Now().UnixNano()
	}
	logger := log.New(os.Stdout, "", log.Ltime)
	s := sim.New(sim.Options{Pilots: *pilots, Speed: *speed, Seed: *seed, Loop: *loop, Log: func(m string) { logger.Print(m) }})

	srv := &http.Server{Addr: *listen, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		srv.Close()
	}()

	// The race day advances when the API is read; tick so the log follows along
	// even when nobody is reading.
	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.Meeting()
			}
		}
	}()

	logger.Printf("FPVTrackside simulator on http://%s/api/v1/meeting (seed %d, speed x%g, Ctrl+C to quit)", *listen, *seed, *speed)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Fatal(err)
	}
}
