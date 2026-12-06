package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
)

// Runner polls FPVTrackside and pushes to GFPV Link whenever what would be
// published changes: a snapshot, or only the live state when nothing else moved
// (laps of the race being flown). FPVTrackside is only read, never told anything.
type Runner struct {
	FPVT     *fpvt.Client
	GFPV     *gfpv.Client
	IDs      *IDs
	Options  Options
	Interval time.Duration
	// RaceInterval is the poll interval while a race is starting or running
	// (0 = Interval), so laps show up quickly.
	RaceInterval time.Duration
	Log          *log.Logger
	Now          func() time.Time

	// OnStep, when set, is told the outcome of every poll (from the Run goroutine).
	OnStep func(StepInfo)

	rebind atomic.Bool

	lastSent    hashes // what the server took (or refused for good)
	sentErr     error  // why the server refused lastSent, nil if it took it
	lastSeen    hashes // the last snapshot built, to stamp live.updated_at on change
	updatedAt   int64
	racing      bool // the last snapshot had a race starting or running
	stages      []fpvt.Stage
	stageRaces  int  // races in the meeting when the stages were read
	noStages    bool // FPVTrackside has no stages API: don't ask again
	blockedTill time.Time
	blockedErr  error
	backoff     time.Duration
	lastProblem string
}

// StepInfo is what one poll did.
type StepInfo struct {
	Time      time.Time
	Event     string         // FPVTrackside event name, "" if it couldn't be read
	Snapshot  *gfpv.Snapshot // what is (or would be) published, nil if FPVTrackside couldn't be read
	Published bool           // a snapshot (or a live-only delta) was pushed and taken by this step
	Revision  int64          // the server's revision after the push
	Err       error          // a *StepError
}

// StepError says which side a problem is on.
type StepError struct {
	Source string // fpvt | bind | gfpv | state
	Err    error
}

func (e *StepError) Error() string { return e.Err.Error() }
func (e *StepError) Unwrap() error { return e.Err }

// RequestRebind lets the next poll publish the FPVTrackside event that is open now,
// even if this race day was publishing another one.
func (r *Runner) RequestRebind() { r.rebind.Store(true) }

// Run polls until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	for {
		if err := r.Step(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			r.problem(err.Error())
			var ge *gfpv.Error
			if errors.As(err, &ge) && !ge.Blocking() && !ge.Rejected() {
				// network or server error: retry, backing off up to a minute
				r.backoff = min(max(2*r.backoff, r.Interval), time.Minute)
			}
		} else {
			r.backoff = 0
		}
		wait := r.Interval
		if r.racing && r.RaceInterval > 0 && r.RaceInterval < wait {
			wait = r.RaceInterval
		}
		if r.backoff > 0 {
			wait = r.backoff
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// Step does one poll: read the meeting, and push it if it changed.
func (r *Runner) Step(ctx context.Context) error {
	info := r.step(ctx)
	if r.OnStep != nil && ctx.Err() == nil {
		r.OnStep(info)
	}
	if info.Err != nil {
		return info.Err
	}
	return nil
}

// readStages reads the Seeder's elimination stages. They only change between races, so
// during a race the last ones are reused, unless races were added: a stage race just
// sent must be matched to its projected heat before the new race gets an id of its own.
// A failure keeps the last ones: brackets are a bonus, the heats and laps still go out.
func (r *Runner) readStages(ctx context.Context, m *fpvt.Meeting) []fpvt.Stage {
	if r.noStages || (r.racing && r.stages != nil && len(m.Races) == r.stageRaces) {
		return r.stages
	}
	st, err := r.FPVT.Stages(ctx)
	switch {
	case errors.Is(err, fpvt.ErrNoStages):
		r.noStages = true
		r.stages = nil
	case err != nil:
		if r.Log != nil {
			r.Log.Printf("reading FPVTrackside stages: %v", err)
		}
	default:
		r.stages, r.stageRaces = st, len(m.Races)
	}
	return r.stages
}

func (r *Runner) step(ctx context.Context) (info StepInfo) {
	info.Time = r.now()
	fail := func(source string, err error) StepInfo {
		info.Err = &StepError{Source: source, Err: err}
		return info
	}

	m, err := r.FPVT.Meeting(ctx)
	if err != nil {
		return fail("fpvt", fmt.Errorf("reading FPVTrackside: %w", err))
	}
	info.Event = m.Event.Name
	rebind := r.rebind.Load()
	if err := r.IDs.Bind(m.Event.ID, m.Event.Name, rebind); err != nil {
		return fail("bind", err)
	}
	if rebind {
		r.rebind.Store(false)
		r.lastSent = hashes{} // publish the new event right away
		r.noStages = false
	}
	m.Stages = r.readStages(ctx, m)
	snap := Convert(m, r.IDs, r.Options)
	info.Snapshot = snap
	r.racing = snap.Live.State == "staging" || snap.Live.State == "racing"
	if err := r.IDs.Save(); err != nil {
		return fail("state", fmt.Errorf("saving ids: %w", err))
	}

	h, err := hashSnapshot(snap)
	if err != nil {
		return fail("state", err)
	}
	if h != r.lastSeen {
		r.lastSeen = h
		r.updatedAt = r.now().UnixMilli()
	}
	ts := r.updatedAt
	snap.Live.UpdatedAt = &ts

	if h == r.lastSent {
		if r.sentErr != nil {
			return fail("gfpv", r.sentErr)
		}
		r.ok()
		return info
	}
	if r.now().Before(r.blockedTill) {
		return fail("gfpv", r.blockedErr) // already reported; wait before asking again
	}
	var rev int64
	liveOnly := h.content == r.lastSent.content && r.sentErr == nil && r.lastSent != (hashes{})
	if liveOnly {
		rev, err = r.GFPV.PushLive(ctx, &gfpv.LiveDelta{Protocol: gfpv.Protocol, PluginVersion: snap.PluginVersion, Live: snap.Live})
	} else {
		rev, err = r.GFPV.PushSnapshot(ctx, snap)
	}
	var ge *gfpv.Error
	switch {
	case err == nil:
		r.lastSent, r.sentErr = h, nil
		r.ok()
		info.Published, info.Revision = true, rev
		if !liveOnly {
			r.Log.Printf("published %q: %d pilots, %d heats, %d races (revision %d)",
				m.Event.Name, len(snap.Pilots), len(snap.Heats), len(snap.Races), rev)
		}
		return info
	case errors.As(err, &ge) && ge.Blocking():
		// Fixed in the GFPV admin (token, event, unlock): try again in a minute.
		r.blockedTill = r.now().Add(time.Minute)
		r.blockedErr = fmt.Errorf("%w (retrying every minute)", err)
		return fail("gfpv", r.blockedErr)
	case errors.As(err, &ge) && ge.Rejected():
		// Don't resend the same content; a change in FPVTrackside will try again.
		r.lastSent, r.sentErr = h, err
		return fail("gfpv", err)
	}
	return fail("gfpv", err)
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// problem logs a problem once, not on every poll.
func (r *Runner) problem(msg string) {
	if msg != r.lastProblem {
		r.Log.Print(msg)
		r.lastProblem = msg
	}
}

func (r *Runner) ok() {
	if r.lastProblem != "" {
		r.Log.Print("back to normal")
		r.lastProblem = ""
	}
}

// hashes of a snapshot as it would be published, without the time stamp:
// everything but live, and live, so a change in live alone can go as a small delta.
type hashes struct{ content, live [32]byte }

func hashSnapshot(s *gfpv.Snapshot) (hashes, error) {
	live := s.Live
	live.UpdatedAt = nil
	lb, err := json.Marshal(live)
	if err != nil {
		return hashes{}, err
	}
	saved := s.Live
	s.Live = gfpv.Live{}
	cb, err := json.Marshal(s)
	s.Live = saved
	if err != nil {
		return hashes{}, err
	}
	return hashes{content: sha256.Sum256(cb), live: sha256.Sum256(lb)}, nil
}
