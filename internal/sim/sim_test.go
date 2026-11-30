package sim

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"fpvt2gfpv/internal/bridge"
	"fpvt2gfpv/internal/fpvt"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newSim(c *clock, pilots int) *Sim {
	return New(Options{Pilots: pilots, Speed: 1, Seed: 42, Now: c.now})
}
func read(t *testing.T, s *Sim) *fpvt.Meeting {
	t.Helper()
	b, err := json.Marshal(s.Meeting())
	if err != nil {
		t.Fatal(err)
	}
	var m fpvt.Meeting
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func TestRaceDayRunsThrough(t *testing.T) {
	c := &clock{t: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	s := newSim(c, 10)

	m := read(t, s)
	// 10 pilots in races of up to 4: 3 races per round, 3 rounds.
	if len(m.Races) != 9 || len(m.Rounds) != 3 || len(m.Pilots) != 10 {
		t.Fatalf("plan: %d races, %d rounds, %d pilots", len(m.Races), len(m.Rounds), len(m.Pilots))
	}
	if m.RaceControl.State != "ready" || m.CurrentRaceID == nil || *m.CurrentRaceID != m.Races[0].ID {
		t.Errorf("start: %+v current %v", m.RaceControl, m.CurrentRaceID)
	}
	if n := len(m.Races[0].Pilots); n < 3 || n > 4 {
		t.Errorf("first race seats: %d", n)
	}

	// Into the first race: laps appear as time passes.
	c.add((readySecs + startingSecs + 10) * time.Second)
	m = read(t, s)
	if m.RaceControl.State != "running" || m.Races[0].State != "running" || m.Races[0].Start == nil {
		t.Fatalf("running: %+v %s", m.RaceControl, m.Races[0].State)
	}
	early := len(m.Races[0].Laps)
	if early == 0 {
		t.Error("holeshots should be in after 10 s")
	}
	if len(m.Races[0].Results) != 0 {
		t.Error("no results while running")
	}
	c.add(20 * time.Second)
	if later := len(read(t, s).Races[0].Laps); later <= early {
		t.Errorf("laps didn't grow: %d -> %d", early, later)
	}

	// Run to the end of the day.
	for i := 0; i < 2000; i++ {
		c.add(5 * time.Second)
		m = read(t, s)
		if m.CurrentRaceID == nil {
			break
		}
	}
	if m.CurrentRaceID != nil || m.RaceControl.State != "none" {
		t.Fatalf("day not over: %+v", m.RaceControl)
	}
	if len(m.Rounds) != 4 || m.Rounds[3].Stage != "Finals" {
		t.Fatalf("finals round: %+v", m.Rounds)
	}
	final := m.Races[len(m.Races)-1]
	if final.Bracket != "Winners" || len(final.Pilots) != 4 || final.State != "finished" {
		t.Errorf("final: %s %d pilots %s", final.Bracket, len(final.Pilots), final.State)
	}
	for _, r := range m.Races {
		if r.State != "finished" || len(r.Results) != len(r.Pilots) {
			t.Errorf("%s: %s, %d results for %d pilots", r.Name, r.State, len(r.Results), len(r.Pilots))
		}
		for i, res := range r.Results {
			if res.Position != i+1 {
				t.Errorf("%s: positions out of order", r.Name)
			}
			if res.Dnf && res.Points != 0 {
				t.Errorf("%s: DNF with points", r.Name)
			}
		}
	}
}

func TestSameSeedSameDay(t *testing.T) {
	c1 := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	c2 := &clock{t: c1.t}
	a, b := newSim(c1, 8), newSim(c2, 8)
	c1.add(2 * time.Minute)
	c2.add(2 * time.Minute)
	ja, _ := json.Marshal(a.Meeting())
	jb, _ := json.Marshal(b.Meeting())
	if string(ja) != string(jb) {
		t.Error("same seed and time must give the same meeting")
	}
}

func TestLoopStartsNewEvent(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	s := New(Options{Pilots: 4, Speed: 1, Seed: 1, Loop: true, Now: c.now})
	first := read(t, s).Event.ID
	for i := 0; i < 2000; i++ {
		c.add(5 * time.Second)
		if read(t, s).Event.ID != first {
			return
		}
	}
	t.Error("no new event with Loop")
}

// The bridge reads the simulator over HTTP and converts it without trouble.
func TestBridgeReadsSimulator(t *testing.T) {
	c := &clock{t: time.Now()}
	s := newSim(c, 12)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ids, _ := bridge.LoadIDs(t.TempDir() + "/ids.json")
	for step := 0; step < 120; step++ {
		c.add(15 * time.Second)
		m, err := fpvt.NewClient(srv.URL).Meeting(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := ids.Bind(m.Event.ID, m.Event.Name, false); err != nil {
			t.Fatal(err)
		}
		snap := bridge.Convert(m, ids, bridge.Options{})
		for _, h := range snap.Heats {
			seen := map[int64]bool{}
			for _, sl := range h.Slots {
				if seen[sl.Node] {
					t.Fatalf("heat %s: duplicate node %d", h.Name, sl.Node)
				}
				seen[sl.Node] = true
			}
		}
		if step == 119 {
			if len(snap.Classes) < 3 || len(snap.Races) == 0 || len(snap.Classes[0].Ranking) == 0 {
				t.Errorf("after 30 min: %d classes, %d races", len(snap.Classes), len(snap.Races))
			}
		}
	}
}
