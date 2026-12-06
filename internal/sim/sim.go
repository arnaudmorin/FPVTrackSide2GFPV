// Package sim imitates an FPVTrackside race day for trying the bridge without
// a race laptop. It serves GET /api/v1/meeting in FPVTrackside's JSON shape
// (FPVTracksideCore Webb/Api: MeetingDto and friends) while races run:
//
//   - a time trial round, two race rounds, then a "Finals" stage: the top 4 on points
//     in one race, or a Seeder elimination stage also served on GET /api/v1/stages:
//     the top 8 (two semis, a losers race and a final) from 8 pilots, the top 16 in
//     double elimination from 16 pilots
//   - every race goes ready → starting → running → finished like the race director's screen
//   - laps appear as they are flown; pilots have a pace, some laps are false reads
//     (invalid), and pilots sometimes crash out (DNF)
//
// It is an imitation, not FPVTrackside: only the fields the bridge reads are
// guaranteed to match.
package sim

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"sync"
	"time"
)

// Phase durations in simulated seconds.
const (
	readySecs    = 8
	startingSecs = 3
	finishedSecs = 6
	maxRaceSecs  = 240
	restartSecs  = 30 // with Loop, pause between two events
)

type Options struct {
	Pilots int     // 4..32
	Speed  float64 // simulated seconds per real second
	Seed   int64
	Loop   bool // start a new event when this one is over
	// Now is the real clock (tests replace it).
	Now func() time.Time
	// Log receives one line per change of race state, may be nil.
	Log func(string)
}

type Sim struct {
	mu  sync.Mutex
	opt Options
	rng *rand.Rand

	realStart time.Time // real time at simulated time simStart
	simStart  time.Time

	event    event
	pilots   []*pilot
	channels []channel
	rounds   []*round
	races    []*race
	current  int // index in races, -1 = none
	phase    string
	phaseAt  time.Time // simulated time the phase began
	finalsOn bool
	stage    *stage // the Finals stage, with 8 pilots or more
	done     bool
	eventNo  int
}

type event struct {
	ID, Name string
	Start    time.Time
}

type pilot struct {
	ID, Name, First, Last string
	Pace                  float64 // mean lap in seconds
	Steady                float64 // lap time spread (fraction)
	Channel               int
}

type channel struct {
	ID, Label string
	Number    int
	MHz       int
}

type round struct {
	ID        string
	Number    int
	Name      string
	EventType string
	Order     int
	Stage     string
}

type race struct {
	ID         string
	Round      *round
	Number     int
	TargetLaps int
	Bracket    string
	Seats      []seat
	State      string    // pending | running | finished
	Start, End time.Time // simulated
	Flights    map[string]*flight
	Duration   float64 // seconds from start to the last crossing + margin
}

type seat struct {
	Pilot   *pilot
	Channel int
}

// flight is one pilot's race, decided at the start and revealed as time passes.
type flight struct {
	Laps     []lap
	Finished bool    // flew the target laps
	EndAt    float64 // race time of the last crossing
}

type lap struct {
	Number int
	Valid  bool
	Length float64 // s
	EndAt  float64 // race time, s
}

var callsigns = []string{
	"Arrow", "Blaze", "Comet", "Drift", "Ember", "Flux", "Ghost", "Hawk",
	"Ion", "Jinx", "Kite", "Lynx", "Mako", "Nova", "Orbit", "Pixel",
	"Quark", "Raven", "Spark", "Turbo", "Umbra", "Vortex", "Wisp", "Xeno",
	"Yeti", "Zephyr", "Astra", "Bolt", "Cinder", "Dash", "Echo", "Fable",
}

var firstNames = []string{"Alex", "Sam", "Charlie", "Robin", "Jade", "Noa", "Max", "Lou", "Eden", "Sasha", "Camille", "Dominique"}
var lastNames = []string{"Martin", "Bernard", "Dubois", "Moreau", "Laurent", "Simon", "Michel", "Garcia", "Roux", "Fournier"}

func New(opt Options) *Sim {
	if opt.Pilots < 4 {
		opt.Pilots = 4
	}
	if opt.Pilots > len(callsigns) {
		opt.Pilots = len(callsigns)
	}
	if opt.Speed <= 0 {
		opt.Speed = 1
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Log == nil {
		opt.Log = func(string) {}
	}
	s := &Sim{opt: opt, rng: rand.New(rand.NewSource(opt.Seed))}
	now := opt.Now()
	s.realStart, s.simStart = now, now
	s.channels = []channel{
		{s.guid(), "R1", 1, 5658}, {s.guid(), "R3", 3, 5732},
		{s.guid(), "R6", 6, 5843}, {s.guid(), "R8", 8, 5917},
	}
	s.newEvent(now)
	return s
}

func (s *Sim) simNow() time.Time {
	real := s.opt.Now().Sub(s.realStart)
	return s.simStart.Add(time.Duration(float64(real) * s.opt.Speed))
}

func (s *Sim) guid() string {
	b := make([]byte, 16)
	s.rng.Read(b)
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (s *Sim) logf(format string, args ...any) { s.opt.Log(fmt.Sprintf(format, args...)) }

func (s *Sim) newEvent(at time.Time) {
	s.eventNo++
	name := "Sim Cup"
	if s.eventNo > 1 {
		name = fmt.Sprintf("Sim Cup #%d", s.eventNo)
	}
	s.event = event{ID: s.guid(), Name: name, Start: at}
	s.pilots = nil
	for i := 0; i < s.opt.Pilots; i++ {
		p := &pilot{
			ID:      s.guid(),
			Name:    callsigns[i],
			Pace:    17 + s.rng.Float64()*7, // 17–24 s laps
			Steady:  0.02 + s.rng.Float64()*0.04,
			Channel: i % len(s.channels),
		}
		if s.rng.Intn(3) > 0 {
			p.First = firstNames[s.rng.Intn(len(firstNames))]
			p.Last = lastNames[s.rng.Intn(len(lastNames))]
		}
		s.pilots = append(s.pilots, p)
	}
	s.rounds, s.races = nil, nil
	s.finalsOn, s.done, s.stage = false, false, nil
	s.addRound("TimeTrial", "", "", s.shuffled(), 4, "None")
	s.addRound("Race", "", "", s.shuffled(), 3, "None")
	s.addRound("Race", "", "", s.shuffled(), 3, "None")
	s.current = 0
	s.logf("event %q: %d pilots, %d races planned", s.event.Name, len(s.pilots), len(s.races))
	s.setPhase("ready", at)
}

func (s *Sim) shuffled() []*pilot {
	ps := append([]*pilot(nil), s.pilots...)
	s.rng.Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] })
	return ps
}

// addRound splits pilots into races of up to 4, one channel each.
func (s *Sim) addRound(eventType, name, stage string, pilots []*pilot, laps int, bracket string) {
	number := 1
	for _, r := range s.rounds {
		if r.EventType == eventType {
			number++
		}
	}
	r := &round{ID: s.guid(), Number: number, Name: name, EventType: eventType, Order: len(s.rounds) + 1, Stage: stage}
	s.rounds = append(s.rounds, r)
	size := len(s.channels)
	groups := (len(pilots) + size - 1) / size
	for g := 0; g < groups; g++ {
		ra := &race{ID: s.guid(), Round: r, Number: g + 1, TargetLaps: laps, Bracket: bracket, State: "pending"}
		// spread pilots evenly: 10 pilots → 4, 3, 3
		for i := g; i < len(pilots); i += groups {
			ra.Seats = append(ra.Seats, seat{Pilot: pilots[i], Channel: len(ra.Seats)})
		}
		s.races = append(s.races, ra)
	}
}

func (s *Sim) setPhase(p string, at time.Time) {
	s.phase, s.phaseAt = p, at
	if s.current >= 0 && s.current < len(s.races) {
		r := s.races[s.current]
		s.logf("%-8s %s", p, raceName(r))
	}
}

// advance moves the race day forward to simulated time now.
func (s *Sim) advance(now time.Time) {
	for i := 0; i < 1000; i++ { // bounded: each step moves at least one phase
		if s.done {
			if !s.opt.Loop || now.Sub(s.phaseAt).Seconds() < restartSecs {
				return
			}
			s.newEvent(s.phaseAt.Add(restartSecs * time.Second))
			continue
		}
		r := s.races[s.current]
		elapsed := now.Sub(s.phaseAt).Seconds()
		switch s.phase {
		case "ready":
			if elapsed < readySecs {
				return
			}
			s.setPhase("starting", s.phaseAt.Add(readySecs*time.Second))
		case "starting":
			if elapsed < startingSecs {
				return
			}
			at := s.phaseAt.Add(startingSecs * time.Second)
			s.fly(r, at)
			s.setPhase("running", at)
		case "running":
			if elapsed < r.Duration {
				return
			}
			r.State = "finished"
			r.End = r.Start.Add(time.Duration(r.Duration * float64(time.Second)))
			s.setPhase("finished", r.End)
		case "finished":
			if elapsed < finishedSecs {
				return
			}
			at := s.phaseAt.Add(finishedSecs * time.Second)
			if s.current == len(s.races)-1 {
				if !s.finalsOn {
					s.addFinals()
				} else {
					s.stageSend()
				}
			}
			if s.current == len(s.races)-1 {
				s.done = true
				s.phaseAt = at
				s.logf("event %q over", s.event.Name)
				continue
			}
			s.current++
			s.setPhase("ready", at)
		}
	}
}

// addFinals: the top 4 on points meet in the Finals stage.
func (s *Sim) addFinals() {
	s.finalsOn = true
	points := map[*pilot]int{}
	best := map[*pilot]float64{}
	for _, r := range s.races {
		for _, res := range s.results(r) {
			points[res.pilot] += res.points
			if b := res.bestLap; b > 0 && (best[res.pilot] == 0 || b < best[res.pilot]) {
				best[res.pilot] = b
			}
		}
	}
	ps := append([]*pilot(nil), s.pilots...)
	sort.SliceStable(ps, func(i, j int) bool {
		if points[ps[i]] != points[ps[j]] {
			return points[ps[i]] > points[ps[j]]
		}
		return best[ps[i]] > 0 && (best[ps[j]] == 0 || best[ps[i]] < best[ps[j]])
	})
	if n := len(ps) / 8 * 8; n >= 8 {
		n = min(n, 16) // a bracket of 8, or 16 with 16 pilots or more
		s.addStage(ps[:n])
		s.logf("finals stage, %d pilots: %s", n, names(ps[:n]))
		return
	}
	s.addRound("Race", "Final", "Finals", ps[:min(4, len(ps))], 3, "Winners")
	s.logf("finals: %s", names(ps[:min(4, len(ps))]))
}

func names(ps []*pilot) string {
	out := ""
	for i, p := range ps {
		if i > 0 {
			out += ", "
		}
		out += p.Name
	}
	return out
}

// fly decides every pilot's laps at the start.
func (s *Sim) fly(r *race, at time.Time) {
	r.State, r.Start, r.Flights = "running", at, map[string]*flight{}
	var last float64
	for _, st := range r.Seats {
		p := st.Pilot
		f := &flight{}
		t := 1.5 + s.rng.Float64()*1.5 // holeshot
		f.Laps = append(f.Laps, lap{Number: 0, Valid: true, Length: t, EndAt: t})
		crashed := false
		for n := 1; n <= r.TargetLaps; n++ {
			if s.rng.Float64() < 0.04 {
				crashed = true // crash: no more crossings
				break
			}
			length := p.Pace * (1 + s.rng.NormFloat64()*p.Steady)
			length = math.Max(length, p.Pace*0.85)
			if s.rng.Float64() < 0.05 {
				// false read part-way through the lap, marked invalid
				ghost := 1 + s.rng.Float64()*3
				f.Laps = append(f.Laps, lap{Number: n, Valid: false, Length: ghost, EndAt: t + ghost})
			}
			t += length
			f.Laps = append(f.Laps, lap{Number: n, Valid: true, Length: round3(length), EndAt: t})
		}
		f.Finished = !crashed
		f.EndAt = t
		r.Flights[p.ID] = f
		last = math.Max(last, t)
	}
	r.Duration = math.Min(last+2, maxRaceSecs)
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

type result struct {
	pilot    *pilot
	position int
	points   int
	time     float64
	laps     int
	dnf      bool
	bestLap  float64
}

// results of a finished race: finishers by time, then the others by laps.
func (s *Sim) results(r *race) []result {
	if r.State != "finished" {
		return nil
	}
	var out []result
	for _, st := range r.Seats {
		f := r.Flights[st.Pilot.ID]
		res := result{pilot: st.Pilot, time: f.EndAt, dnf: !f.Finished}
		for _, l := range f.Laps {
			if l.Valid && l.Number > 0 {
				res.laps++
				if res.bestLap == 0 || l.Length < res.bestLap {
					res.bestLap = l.Length
				}
			}
		}
		out = append(out, res)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if r.Round.EventType == "TimeTrial" && a.bestLap != b.bestLap {
			return a.bestLap > 0 && (b.bestLap == 0 || a.bestLap < b.bestLap)
		}
		if a.dnf != b.dnf {
			return !a.dnf
		}
		if a.laps != b.laps {
			return a.laps > b.laps
		}
		return a.time < b.time
	})
	pts := []int{10, 8, 6, 4}
	for i := range out {
		out[i].position = i + 1
		if r.Round.EventType == "Race" && !out[i].dnf && i < len(pts) {
			out[i].points = pts[i]
		}
	}
	return out
}

func raceName(r *race) string {
	if r.Round.EventType == "TimeTrial" {
		return fmt.Sprintf("Time Trial %d-%d", r.Round.Number, r.Number)
	}
	return fmt.Sprintf("Race %d-%d", r.Round.Number, r.Number)
}
