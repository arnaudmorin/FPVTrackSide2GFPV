package sim

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"fpvt2gfpv/internal/bridge"
	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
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
	// 10 pilots: the top 8 fly a stage, two semis then the losers race and the final.
	if len(m.Races) != 9+4 {
		t.Fatalf("races: %d", len(m.Races))
	}
	final, losers := m.Races[len(m.Races)-1], m.Races[len(m.Races)-2]
	if final.Bracket != "Winners" || len(final.Pilots) != 4 || final.State != "finished" || losers.Bracket != "Losers" {
		t.Errorf("final: %s %d pilots %s, losers %s", final.Bracket, len(final.Pilots), final.State, losers.Bracket)
	}
	sts := s.Stages()
	if len(sts) != 1 || !sts[0].IsComplete || sts[0].Champion == nil || *sts[0].Champion != final.Results[0].Name ||
		len(sts[0].Standings) != 8 || sts[0].Standings[0].PilotID != final.Results[0].PilotID || len(sts[0].Diagrams[0].Edges) != 4 {
		t.Errorf("stage: %+v", sts)
	}
	for _, sr := range sts[0].Races {
		if sr.State != "finished" || sr.FpvRaceID == nil || len(sr.Pilots) != 4 {
			t.Errorf("stage race %s: %s %d pilots", sr.ID, sr.State, len(sr.Pilots))
		}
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
	cl := fpvt.NewClient(srv.URL)
	sawProjected := false
	var snap *gfpv.Snapshot
	for step := 0; step < 240; step++ {
		c.add(15 * time.Second)
		m, err := cl.Meeting(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if m.Stages, err = cl.Stages(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := ids.Bind(m.Event.ID, m.Event.Name, false); err != nil {
			t.Fatal(err)
		}
		snap = bridge.Convert(m, ids, bridge.Options{})
		for _, h := range snap.Heats {
			seen := map[int64]bool{}
			for _, sl := range h.Slots {
				if seen[sl.Node] {
					t.Fatalf("heat %s: duplicate node %d", h.Name, sl.Node)
				}
				seen[sl.Node] = true
			}
		}
		for _, h := range snap.Heats {
			if h.Status == "projected" {
				sawProjected = true
			}
		}
		if step == 119 {
			if len(snap.Classes) < 3 || len(snap.Races) == 0 || len(snap.Classes[0].Ranking) == 0 {
				t.Errorf("after 30 min: %d classes, %d races", len(snap.Classes), len(snap.Races))
			}
		}
	}
	// By now the day is over: the Finals are a bracket, with seeds and the stage standings.
	var finals *gfpv.Class
	for i := range snap.Classes {
		if snap.Classes[i].Name == "Finals" {
			finals = &snap.Classes[i]
		}
	}
	if finals == nil || finals.Kind != "bracket" || len(finals.Ranking) != 8 || !sawProjected {
		t.Fatalf("finals: %+v, saw projected heats: %v", finals, sawProjected)
	}
	seeds := 0
	for _, h := range snap.Heats {
		for _, sl := range h.Slots {
			if sl.Seed != nil {
				seeds++
			}
		}
	}
	if seeds != 8 {
		t.Errorf("seeded seats: %d, want 8 (losers race and final)", seeds)
	}
}

// 24 pilots: the top 16 fly a double elimination, published as a 14-heat bracket.
func TestSixteenPilotBracket(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)}
	s := newSim(c, 24)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	cl := fpvt.NewClient(srv.URL)
	ids, _ := bridge.LoadIDs(t.TempDir() + "/ids.json")
	var snap *gfpv.Snapshot
	projected := map[string]int64{} // heat name → id while projected
	for i := 0; i < 3000; i++ {
		c.add(10 * time.Second)
		m, err := cl.Meeting(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if m.Stages, err = cl.Stages(context.Background()); err != nil {
			t.Fatal(err)
		}
		ids.Bind(m.Event.ID, m.Event.Name, false)
		snap = bridge.Convert(m, ids, bridge.Options{})
		for _, h := range snap.Heats {
			if h.Status == "projected" {
				projected[h.Name] = h.ID
			}
		}
		if m.CurrentRaceID == nil {
			break
		}
	}

	st := s.Stages()[0]
	if len(st.Races) != 14 || !st.IsComplete || len(st.Standings) != 16 {
		t.Fatalf("stage: %d races, complete %v, %d standings", len(st.Races), st.IsComplete, len(st.Standings))
	}
	for _, r := range st.Races {
		if r.State != "finished" || len(r.Pilots) != 4 {
			t.Errorf("%s: %s, %d pilots", r.ID, r.State, len(r.Pilots))
		}
	}
	gf := st.Races[13]
	if *st.Champion != gf.Pilots[0].Name || st.Standings[0].PilotID != gf.Pilots[0].PilotID || st.Standings[3].Detail != "Grand Final" {
		t.Errorf("champion %s, standings %+v", *st.Champion, st.Standings[:4])
	}

	var bracket int
	seeds := 0
	ids2 := map[string]int64{}
	for _, cl := range snap.Classes {
		if cl.Kind == "bracket" {
			bracket++
			for _, h := range snap.Heats {
				if h.ClassID != nil && *h.ClassID == cl.ID {
					ids2[h.Name] = h.ID
					for _, sl := range h.Slots {
						if sl.Seed != nil {
							seeds++
						}
					}
				}
			}
		}
	}
	// Every race after round 1 has 4 seeded seats: 10 races.
	if bracket != 1 || len(ids2) != 14 || seeds != 40 {
		t.Errorf("bracket classes %d, heats %d, seeded seats %d", bracket, len(ids2), seeds)
	}
	if len(projected) != 10 {
		t.Errorf("projected heats seen: %d, want 10", len(projected))
	}
	for name, id := range projected {
		if ids2[name] != id {
			t.Errorf("%s: projected as heat %d, flown as %d", name, id, ids2[name])
		}
	}
}
