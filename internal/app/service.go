package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"fpvt2gfpv/internal/bridge"
	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
)

const logLines = 200

// Service owns the settings and the polling loop, and keeps what the page shows.
type Service struct {
	Version string
	dir     string
	stderr  io.Writer

	mu      sync.Mutex
	cfg     Config
	runner  *bridge.Runner
	cancel  context.CancelFunc
	done    chan struct{}
	status  Status
	snap    []byte // last snapshot built, as JSON
	logs    []LogLine
	started time.Time
}

type Status struct {
	Running   bool        `json:"running"`
	Missing   []string    `json:"missing"`
	PublicURL string      `json:"public_url"`
	FPVT      SideStatus  `json:"fpvt"`
	GFPV      SideStatus  `json:"gfpv"`
	Rebind    *RebindInfo `json:"rebind"`
	SnapAt    int64       `json:"snapshot_at"` // when the published content last changed (ms)
	Log       []LogLine   `json:"log"`
	Version   string      `json:"version"`
	DataDir   string      `json:"data_dir"`
}

type SideStatus struct {
	State    string `json:"state"` // unknown | ok | error
	Event    string `json:"event,omitempty"`
	At       int64  `json:"at,omitempty"` // last success (ms)
	Revision int64  `json:"revision,omitempty"`
	Error    string `json:"error,omitempty"`
}

type RebindInfo struct {
	Open  string `json:"open"`
	Bound string `json:"bound"`
}

type LogLine struct {
	At  int64  `json:"at"`
	Msg string `json:"msg"`
}

// NewService loads the settings from dir and resumes publishing if it was on.
func NewService(dir, version string, stderr io.Writer) (*Service, error) {
	s := &Service{Version: version, dir: dir, stderr: stderr}
	cfg, err := loadConfig(s.configPath())
	if err != nil {
		s.logf("settings not read, starting from defaults: %v", err)
	}
	s.cfg = cfg
	s.resetStatus()
	if cfg.Enabled && len(cfg.Missing()) == 0 {
		if err := s.Start(); err != nil {
			s.logf("could not resume publishing: %v", err)
		}
	}
	return s, nil
}

func (s *Service) configPath() string { return filepath.Join(s.dir, "config.json") }

// Config returns the settings (with the token).
func (s *Service) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// SetConfig saves new settings. An empty token keeps the saved one.
// If publishing is on, it restarts with the new settings.
func (s *Service) SetConfig(c Config) error {
	if err := c.Normalize(); err != nil {
		return err
	}
	s.mu.Lock()
	if c.Token == "" {
		c.Token = s.cfg.Token
	}
	if c.Event != s.cfg.Event && c.Token == s.cfg.Token && s.cfg.Event != "" {
		// A token belongs to one race day; don't send the old one to another.
		c.Token = ""
	}
	running := s.runner != nil
	c.Enabled = s.cfg.Enabled
	if err := saveConfig(s.configPath(), c); err != nil {
		s.mu.Unlock()
		return fmt.Errorf("saving settings: %w", err)
	}
	s.cfg = c
	s.mu.Unlock()
	s.logf("settings saved")

	if running {
		s.stop(false)
		if len(c.Missing()) > 0 {
			return nil
		}
		return s.Start()
	}
	s.mu.Lock()
	s.resetStatus()
	s.mu.Unlock()
	return nil
}

// Start begins publishing with the saved settings.
func (s *Service) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runner != nil {
		return nil
	}
	c := s.cfg
	if m := c.Missing(); len(m) > 0 {
		return fmt.Errorf("fill in %s first", strings.Join(m, ", "))
	}
	ids, err := bridge.LoadIDs(stateFile(s.dir, c.Event))
	if err != nil {
		return err
	}
	g := gfpv.NewClient(c.Server, c.Event, c.Token)
	r := &bridge.Runner{
		FPVT:     fpvt.NewClient(c.FPVTURL),
		GFPV:     g,
		IDs:      ids,
		Options:  bridge.Options{PublishNames: c.PublishNames, ConsecutiveLaps: c.ConsecutiveLaps, PluginVersion: "fpvt2gfpv " + s.Version},
		Interval: time.Duration(c.IntervalSeconds) * time.Second,
		// During a race, laps should reach pilots' phones within about a second.
		RaceInterval: time.Second,
		Log:          log.New(logWriter{s}, "", 0),
		OnStep:       s.onStep,
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.runner, s.cancel, s.done = r, cancel, done
	s.resetStatus()
	s.status.Running = true
	if !s.cfg.Enabled {
		s.cfg.Enabled = true
		_ = saveConfig(s.configPath(), s.cfg)
	}
	s.logfLocked("publishing: reading %s every %ds, publishing to %s", c.FPVTURL, c.IntervalSeconds, g.PublicURL())

	go func() {
		defer close(done)
		if err := g.Health(ctx); err != nil && ctx.Err() == nil {
			r.Log.Print(err.Error())
		}
		r.Run(ctx)
	}()
	return nil
}

// Stop stops publishing (what is online stays online).
func (s *Service) Stop() { s.stop(true) }

func (s *Service) stop(disable bool) {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.runner, s.cancel, s.done = nil, nil, nil
	if disable && s.cfg.Enabled {
		s.cfg.Enabled = false
		_ = saveConfig(s.configPath(), s.cfg)
	}
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
	s.mu.Lock()
	s.status.Running = false
	s.mu.Unlock()
	s.logf("publishing stopped")
}

// Rebind lets the next poll publish the event open in FPVTrackside instead.
func (s *Service) Rebind() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runner == nil {
		return errors.New("publishing is not running")
	}
	s.runner.RequestRebind()
	s.logfLocked("switching the race day to %q", s.status.FPVT.Event)
	return nil
}

func (s *Service) onStep(info bridge.StepInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := info.Time.UnixMilli()
	st := &s.status
	var se *bridge.StepError
	errors.As(info.Err, &se)

	if se != nil && se.Source == "fpvt" {
		st.FPVT.State, st.FPVT.Error = "error", se.Error()
		return
	}
	st.FPVT = SideStatus{State: "ok", Event: info.Event, At: at}

	var be *bridge.BindError
	if errors.As(info.Err, &be) {
		st.Rebind = &RebindInfo{Open: be.Open, Bound: be.Bound}
		st.GFPV.State, st.GFPV.Error = "error", "not publishing: another event is open in FPVTrackside"
		return
	}
	st.Rebind = nil
	if info.Snapshot != nil {
		if b, err := json.Marshal(info.Snapshot); err == nil {
			s.snap = b
			if info.Snapshot.Live.UpdatedAt != nil {
				st.SnapAt = *info.Snapshot.Live.UpdatedAt
			}
		}
	}
	switch {
	case se != nil:
		st.GFPV.State, st.GFPV.Error = "error", se.Error()
	case info.Published:
		st.GFPV = SideStatus{State: "ok", At: at, Revision: info.Revision}
	default:
		st.GFPV.State, st.GFPV.Error = "ok", ""
	}
}

// Status is what the page polls.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	st.Missing = s.cfg.Missing()
	if st.Missing == nil {
		st.Missing = []string{}
	}
	if s.cfg.Server != "" && s.cfg.Event != "" {
		st.PublicURL = gfpv.NewClient(s.cfg.Server, s.cfg.Event, "").PublicURL()
	}
	st.Log = append([]LogLine{}, s.logs...) // [] not null for the page
	st.Version, st.DataDir = s.Version, s.dir
	return st
}

// Snapshot is the last snapshot built (published or about to be), or nil.
func (s *Service) Snapshot() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snap
}

func (s *Service) resetStatus() {
	s.status = Status{
		Running: s.runner != nil,
		FPVT:    SideStatus{State: "unknown"},
		GFPV:    SideStatus{State: "unknown"},
	}
	s.snap = nil
}

// Close stops publishing without changing the saved "enabled" setting,
// so it resumes on the next start.
func (s *Service) Close() { s.stop(false) }

// ---- connection test ------------------------------------------------------

type TestResult struct {
	FPVT TestSide `json:"fpvt"`
	GFPV TestSide `json:"gfpv"`
}

type TestSide struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// Test checks the given settings without publishing anything.
func (s *Service) Test(ctx context.Context, c Config) TestResult {
	var res TestResult
	if err := c.Normalize(); err != nil {
		res.FPVT.Message = err.Error()
		res.GFPV.Message = err.Error()
		return res
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if c.FPVTURL == "" {
			res.FPVT.Message = "no address"
			return
		}
		m, err := fpvt.NewClient(c.FPVTURL).Meeting(ctx)
		if err != nil {
			res.FPVT.Message = err.Error()
			return
		}
		res.FPVT.OK = true
		res.FPVT.Message = fmt.Sprintf("event %q: %d pilots, %d races", m.Event.Name, len(m.Pilots), len(m.Races))
	}()
	go func() {
		defer wg.Done()
		g := gfpv.NewClient(c.Server, c.Event, "")
		if err := g.Health(ctx); err != nil {
			res.GFPV.Message = err.Error()
			return
		}
		if c.Event == "" {
			res.GFPV.Message = "server OK; no event ID yet"
			return
		}
		ev, err := g.EventInfo(ctx)
		var ge *gfpv.Error
		if errors.As(err, &ge) && ge.Status == 404 {
			res.GFPV.Message = fmt.Sprintf("no race day %q on this server", c.Event)
			return
		}
		if err != nil {
			res.GFPV.Message = err.Error()
			return
		}
		res.GFPV.OK = ev.Status == "live"
		res.GFPV.Message = fmt.Sprintf("race day %q (%s)", ev.Name, ev.Status)
		if ev.Status != "live" {
			res.GFPV.Message += ": set it live in the admin to publish"
		} else if c.Token == "" && s.Config().Token == "" {
			res.GFPV.Message += "; push token still missing"
		} else {
			res.GFPV.Message += "; the token is checked on the first publication"
		}
	}()
	wg.Wait()
	return res
}

// ---- log ------------------------------------------------------------------

func (s *Service) logf(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logfLocked(format, args...)
}

func (s *Service) logfLocked(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	now := time.Now()
	s.logs = append(s.logs, LogLine{At: now.UnixMilli(), Msg: msg})
	if len(s.logs) > logLines {
		s.logs = s.logs[len(s.logs)-logLines:]
	}
	if s.stderr != nil {
		fmt.Fprintf(s.stderr, "%s %s\n", now.Format("2006/01/02 15:04:05"), msg)
	}
}

// logWriter takes the runner's log lines.
type logWriter struct{ s *Service }

func (w logWriter) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		w.s.logf("%s", line)
	}
	return len(p), nil
}
