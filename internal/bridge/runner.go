package bridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
)

// Runner polls FPVTrackside and pushes a snapshot to GFPV Link whenever what
// would be published changes. FPVTrackside is only read, never told anything.
type Runner struct {
	FPVT     *fpvt.Client
	GFPV     *gfpv.Client // nil in dry-run
	IDs      *IDs
	Options  Options
	Interval time.Duration
	Rebind   bool
	Log      *log.Logger
	Now      func() time.Time

	// DryRun, when set, receives each snapshot instead of it being pushed.
	DryRun func(*gfpv.Snapshot) error

	lastSent    [32]byte // hash of the last snapshot the server took (or refused for good)
	lastSeen    [32]byte // hash of the last snapshot built, to stamp live.updated_at on change
	updatedAt   int64
	blockedTill time.Time
	backoff     time.Duration
	lastProblem string
}

// Run polls until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) error {
	for {
		wait := r.Interval
		if err := r.Step(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			r.problem(err.Error())
			var ge *gfpv.Error
			if errors.As(err, &ge) && !ge.Blocking() && !ge.Rejected() {
				// network or server error: retry, backing off up to a minute
				r.backoff = min(max(2*r.backoff, r.Interval), time.Minute)
				wait = r.backoff
			}
		} else {
			r.backoff = 0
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
	m, err := r.FPVT.Meeting(ctx)
	if err != nil {
		return fmt.Errorf("reading FPVTrackside: %w", err)
	}
	if err := r.IDs.Bind(m.Event.ID, m.Event.Name, r.Rebind); err != nil {
		return err
	}
	snap := Convert(m, r.IDs, r.Options)
	if err := r.IDs.Save(); err != nil {
		return fmt.Errorf("saving ids: %w", err)
	}

	h, err := hash(snap)
	if err != nil {
		return err
	}
	if h == r.lastSent {
		r.ok()
		return nil
	}
	if h != r.lastSeen {
		r.lastSeen = h
		r.updatedAt = r.now().UnixMilli()
	}
	ts := r.updatedAt
	snap.Live.UpdatedAt = &ts

	if r.DryRun != nil {
		r.lastSent = h
		return r.DryRun(snap)
	}
	if r.now().Before(r.blockedTill) {
		return nil // already reported; wait before asking again
	}
	rev, err := r.GFPV.PushSnapshot(ctx, snap)
	var ge *gfpv.Error
	switch {
	case err == nil:
		r.lastSent = h
		r.ok()
		r.Log.Printf("published %q: %d pilots, %d heats, %d races (revision %d)",
			m.Event.Name, len(snap.Pilots), len(snap.Heats), len(snap.Races), rev)
		return nil
	case errors.As(err, &ge) && ge.Blocking():
		// Fixed in the GFPV admin (token, event, unlock): try again in a minute.
		r.blockedTill = r.now().Add(time.Minute)
		return fmt.Errorf("%w (retrying every minute)", err)
	case errors.As(err, &ge) && ge.Rejected():
		// Don't resend the same content; a change in FPVTrackside will try again.
		r.lastSent = h
		return err
	}
	return err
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

// hash of the snapshot as it would be published, without the time stamp.
func hash(s *gfpv.Snapshot) ([32]byte, error) {
	saved := s.Live.UpdatedAt
	s.Live.UpdatedAt = nil
	b, err := json.Marshal(s)
	s.Live.UpdatedAt = saved
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(b), nil
}
