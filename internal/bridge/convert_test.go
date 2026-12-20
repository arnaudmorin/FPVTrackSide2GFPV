package bridge

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
)

func loadMeeting(t *testing.T) *fpvt.Meeting {
	t.Helper()
	b, err := os.ReadFile("testdata/meeting.json")
	if err != nil {
		t.Fatal(err)
	}
	var m fpvt.Meeting
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return &m
}

func newIDs(t *testing.T) *IDs {
	t.Helper()
	ids, err := LoadIDs(filepath.Join(t.TempDir(), "ids.json"))
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func convert(t *testing.T, m *fpvt.Meeting, ids *IDs, opt Options) *gfpv.Snapshot {
	t.Helper()
	if err := ids.Bind(m.Event.ID, m.Event.Name, false); err != nil {
		t.Fatal(err)
	}
	return Convert(m, ids, opt)
}

func pilotID(t *testing.T, s *gfpv.Snapshot, callsign string) int64 {
	t.Helper()
	for _, p := range s.Pilots {
		if p.Callsign == callsign {
			return p.ID
		}
	}
	t.Fatalf("no pilot %q", callsign)
	return 0
}

func TestConvertClasses(t *testing.T) {
	s := convert(t, loadMeeting(t), newIDs(t), Options{})
	if len(s.Classes) != 3 {
		t.Fatalf("classes: got %d, want 3 (the round without races is left out): %+v", len(s.Classes), s.Classes)
	}
	tt, races, finals := s.Classes[0], s.Classes[1], s.Classes[2]

	// Time trial first: its round runs first even though the meeting lists it second.
	if tt.Name != "Time trial" || tt.Kind != "qualifier" || tt.Order != 1 {
		t.Errorf("time trial class: %+v", tt)
	}
	if tt.RankingLabel == nil || *tt.RankingLabel != "Best 2 consecutive laps" {
		t.Errorf("time trial label: %v", tt.RankingLabel)
	}
	// Bravo 18.000+19.000, Alpha 20.500+19.250 (the invalid 1.2 s lap is ignored); Delta is a practice pilot.
	want := []gfpv.Rank{
		{PilotID: pilotID(t, s, "Bravo"), Position: 1, Metric: ptr("0:37.000")},
		{PilotID: pilotID(t, s, "Alpha"), Position: 2, Metric: ptr("0:39.750")},
	}
	if !reflect.DeepEqual(tt.Ranking, want) {
		t.Errorf("time trial ranking:\n got %s\nwant %s", js(tt.Ranking), js(want))
	}

	if races.Name != "Races" || races.Kind != "qualifier" || races.RankingLabel == nil || *races.RankingLabel != "Points" {
		t.Errorf("races class: %+v", races)
	}
	// Only the finished race counts; Echo left the event but flew, so is ranked.
	want = []gfpv.Rank{
		{PilotID: pilotID(t, s, "Alpha"), Position: 1, Metric: ptr("10 pts")},
		{PilotID: pilotID(t, s, "Charlie"), Position: 2, Metric: ptr("8 pts")},
		{PilotID: pilotID(t, s, "Echo (removed)"), Position: 3, Metric: ptr("0 pts")},
	}
	if !reflect.DeepEqual(races.Ranking, want) {
		t.Errorf("races ranking:\n got %s\nwant %s", js(races.Ranking), js(want))
	}

	// Bracket races: no seeds in FPVTrackside's meeting, so not drawn as a bracket.
	if finals.Name != "Finals" || finals.Kind != "other" || finals.RankingLabel != nil || len(finals.Ranking) != 0 || finals.Ranking == nil {
		t.Errorf("finals class: %+v", finals)
	}
}

func TestConvertPilots(t *testing.T) {
	m := loadMeeting(t)
	s := convert(t, m, newIDs(t), Options{})
	if len(s.Pilots) != 5 {
		t.Fatalf("pilots: %s", js(s.Pilots))
	}
	for _, p := range s.Pilots {
		if p.Name != nil {
			t.Errorf("name published without -names: %+v", p)
		}
	}
	s = convert(t, m, newIDs(t), Options{PublishNames: true})
	names := map[string]*string{}
	for _, p := range s.Pilots {
		names[p.Callsign] = p.Name
	}
	if names["Alpha"] == nil || *names["Alpha"] != "Alice Martin" || names["Charlie"] == nil || *names["Charlie"] != "Chris" || names["Bravo"] != nil {
		t.Errorf("names: %s", js(names))
	}
}

func TestConvertHeats(t *testing.T) {
	s := convert(t, loadMeeting(t), newIDs(t), Options{})
	if len(s.Heats) != 4 {
		t.Fatalf("heats: %s", js(s.Heats))
	}
	for i, h := range s.Heats {
		if h.Order != int64(i+1) || h.Status != "confirmed" || h.ClassID == nil {
			t.Errorf("heat %d: %+v", i, h)
		}
	}
	// Node = channel position in the event (R1 R3 R6 R8); a pilot without a channel takes the first free node.
	race11 := s.Heats[1]
	if race11.Name != "Race 1-1" || *race11.ClassID != s.Classes[1].ID {
		t.Errorf("race 1-1: %+v", race11)
	}
	nodes := map[int64]int64{}
	for _, sl := range race11.Slots {
		nodes[*sl.PilotID] = sl.Node
	}
	wantNodes := map[int64]int64{pilotID(t, s, "Alpha"): 0, pilotID(t, s, "Echo (removed)"): 1, pilotID(t, s, "Charlie"): 3}
	if !reflect.DeepEqual(nodes, wantNodes) {
		t.Errorf("race 1-1 nodes: got %v want %v", nodes, wantNodes)
	}
	if f := race11.Slots[0].Freq; f == nil || *f.Label != "R1" || *f.MHz != 5658 {
		t.Errorf("race 1-1 freq: %s", js(race11.Slots[0]))
	}
	if race11.Slots[1].Freq != nil {
		t.Errorf("no channel should give no freq: %s", js(race11.Slots[1]))
	}
	// Two pilots on the same channel still get distinct nodes.
	if sl := s.Heats[2].Slots; len(sl) != 2 || sl[0].Node == sl[1].Node {
		t.Errorf("race 1-2 slots: %s", js(sl))
	}
	if got := s.Heats[3].Name; got != "Final – Race 1 (Winners)" {
		t.Errorf("final heat name: %q", got)
	}
}

func TestConvertRaces(t *testing.T) {
	s := convert(t, loadMeeting(t), newIDs(t), Options{})
	// The pending final has no race yet; the running race 1-2 is in live.race.
	if len(s.Races) != 2 {
		t.Fatalf("races: %s", js(s.Races))
	}
	tt := s.Races[0]
	if tt.HeatID != s.Heats[0].ID || tt.Round != 1 || *tt.ClassID != s.Classes[0].ID {
		t.Errorf("time trial race: %+v", tt)
	}
	if want := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC).UnixMilli(); tt.StartedAt == nil || *tt.StartedAt != want {
		t.Errorf("started_at: %v want %d", tt.StartedAt, want)
	}
	alpha := gfpv.Result{
		PilotID:    pilotID(t, s, "Alpha"),
		Position:   ptr[int64](2),
		Laps:       []int64{20500, 19250, 21000}, // holeshot and invalid lap removed
		TotalMs:    ptr[int64](63850),
		BestLapMs:  ptr[int64](19250),
		HoleshotMs: ptr[int64](3100),
	}
	if tt.TargetLaps != nil {
		t.Errorf("a time trial has no target laps: %d", *tt.TargetLaps)
	}
	if len(tt.Results) != 3 || tt.Results[0].PilotID != pilotID(t, s, "Bravo") || !reflect.DeepEqual(tt.Results[1], alpha) {
		t.Errorf("time trial results:\n got %s\nwant [Bravo, %s, Delta]", js(tt.Results), js(alpha))
	}

	r11 := s.Races[1]
	last := r11.Results[len(r11.Results)-1]
	if last.PilotID != pilotID(t, s, "Echo (removed)") || last.Position != nil || last.TotalMs != nil || last.BestLapMs != nil || last.Laps == nil {
		t.Errorf("DNF result: %s", js(last))
	}

	if r11.TargetLaps == nil || *r11.TargetLaps != 3 {
		t.Errorf("race 1-1 target laps: %v", r11.TargetLaps)
	}
	if c := s.Classes[0]; c.ConsecutiveLaps == nil || *c.ConsecutiveLaps != 2 {
		t.Errorf("consecutive laps from the event's PB laps: %s", js(c))
	}
	if c := s.Classes[2]; c.ConsecutiveLaps != nil {
		t.Errorf("a bracket class has no Best N: %s", js(c))
	}
}

func TestConvertLiveRace(t *testing.T) {
	m := loadMeeting(t)
	bravo := m.Pilots[1].ID
	running := &m.Races[2]
	running.Laps = []fpvt.Lap{
		{PilotID: bravo, Number: 0, Valid: true, LengthSeconds: 2.2},
		{PilotID: bravo, Number: 1, Valid: true, LengthSeconds: 18.5},
		{PilotID: bravo, Number: 2, Valid: false, LengthSeconds: 0.4},
		{PilotID: bravo, Number: 2, Valid: true, LengthSeconds: 18.25},
		{PilotID: bravo, Number: 3, Valid: true, LengthSeconds: 18.0},
	}
	s := convert(t, m, newIDs(t), Options{})
	lr := s.Live.Race
	if lr == nil || lr.HeatID != s.Heats[2].ID || lr.TargetLaps == nil || *lr.TargetLaps != 3 || lr.StartedAt == nil {
		t.Fatalf("live race: %s", js(lr))
	}
	want := []gfpv.LiveResult{
		{PilotID: pilotID(t, s, "Bravo"), HoleshotMs: ptr[int64](2200), Laps: []int64{18500, 18250, 18000}, Finished: true},
		{PilotID: pilotID(t, s, "Delta"), Laps: []int64{}},
	}
	if !reflect.DeepEqual(lr.Results, want) {
		t.Errorf("live results:\n got %s\nwant %s", js(lr.Results), js(want))
	}
	// Its laps don't move the class ranking until it is finished.
	before := js(s.Classes)
	running.Laps = append(running.Laps, fpvt.Lap{PilotID: bravo, Number: 4, Valid: true, LengthSeconds: 1})
	if after := js(convert(t, m, newIDs(t), Options{}).Classes); after != before {
		t.Errorf("a running race changed the classes:\n%s\n%s", before, after)
	}
	running.State = "finished"
	if s := convert(t, m, newIDs(t), Options{}); s.Live.Race != nil || len(s.Races) != 3 {
		t.Errorf("a finished race leaves live.race for races: %s", js(s.Live))
	}
}

func TestConvertLive(t *testing.T) {
	m := loadMeeting(t)
	s := convert(t, m, newIDs(t), Options{})
	if s.Live.State != "racing" || s.Live.CurrentHeatID == nil || *s.Live.CurrentHeatID != s.Heats[2].ID || s.Live.UpdatedAt != nil {
		t.Errorf("live: %s", js(s.Live))
	}
	for state, want := range map[string]string{"none": "idle", "ready": "idle", "starting": "staging", "finished": "done"} {
		m.RaceControl.State = state
		if got := Convert(m, newIDs(t), Options{}).Live.State; got != want {
			t.Errorf("race control %q: got %q want %q", state, got, want)
		}
	}
	m.CurrentRaceID = nil
	if s := Convert(m, newIDs(t), Options{}); s.Live.CurrentHeatID != nil {
		t.Errorf("no current race: %s", js(s.Live))
	}
}

// The same FPVTrackside objects keep their ids across restarts and reorderings,
// and new ones get new numbers.
func TestIDsStable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ids.json")
	ids, _ := LoadIDs(path)
	m := loadMeeting(t)
	first := convert(t, m, ids, Options{})
	if err := ids.Save(); err != nil {
		t.Fatal(err)
	}

	ids, err := LoadIDs(path)
	if err != nil {
		t.Fatal(err)
	}
	m = loadMeeting(t)
	m.Pilots[0], m.Pilots[3] = m.Pilots[3], m.Pilots[0]
	m.Pilots = append(m.Pilots, fpvt.Pilot{ID: "p-new", Name: "Foxtrot"})
	second := convert(t, m, ids, Options{})

	if pilotID(t, first, "Alpha") != pilotID(t, second, "Alpha") || first.Heats[3].ID != second.Heats[3].ID || first.Classes[2].ID != second.Classes[2].ID {
		t.Error("ids changed after reload")
	}
	seen := map[int64]bool{}
	for _, p := range second.Pilots {
		if seen[p.ID] {
			t.Errorf("duplicate pilot id %d", p.ID)
		}
		seen[p.ID] = true
	}
	if pilotID(t, second, "Foxtrot") != 6 {
		t.Errorf("new pilot id: %d", pilotID(t, second, "Foxtrot"))
	}
}

func TestBind(t *testing.T) {
	ids := newIDs(t)
	if err := ids.Bind("e1", "Cup", false); err != nil {
		t.Fatal(err)
	}
	ids.Get("pilot", "x")
	if err := ids.Bind("e2", "Other", false); err == nil {
		t.Fatal("another event must be refused without rebind")
	}
	if err := ids.Bind("e2", "Other", true); err != nil {
		t.Fatal(err)
	}
	if ids.Get("pilot", "y") != 1 {
		t.Error("rebind must start ids over")
	}
}

func TestEmptyMeeting(t *testing.T) {
	m := &fpvt.Meeting{Event: fpvt.Event{ID: "e", Name: "Empty"}}
	s := convert(t, m, newIDs(t), Options{})
	b, _ := json.Marshal(s)
	want := `{"protocol":2,"plugin_version":"","classes":[],"pilots":[],"heats":[],"races":[],"live":{"current_heat_id":null,"state":"idle","updated_at":null,"race":null}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A double-elimination stage: W1-1 was flown as "Race 1-1", W2-1 is sent as "Race 2-1",
// L1-1 and the final are not in FPVTrackside yet.
func stageMeeting(t *testing.T) *fpvt.Meeting {
	m := loadMeeting(t)
	finalsRound := m.Races[3].RoundID
	m.Races[1].RoundID = finalsRound
	ref := func(s string) *string { return &s }
	pilot := func(id, name string) fpvt.StagePilot { return fpvt.StagePilot{PilotID: id, Name: name} }
	alpha := pilot("p0000000-0000-0000-0000-00000000000a", "Alpha")
	charlie := pilot("p0000000-0000-0000-0000-00000000000c", "Charlie")
	delta := pilot("p0000000-0000-0000-0000-00000000000d", "Delta")
	echo := pilot(m.Races[1].Pilots[2].PilotID, "Echo (removed)")
	m.Stages = []fpvt.Stage{{
		ID: 3, Name: "Finals", Format: "elimination",
		Races: []fpvt.StageRace{
			{ID: "W1-1", Title: "Winners Round 1 — Race 1", State: "finished", FpvRaceID: ref(m.Races[1].ID), Pilots: []fpvt.StagePilot{alpha, charlie, echo}},
			{ID: "W2-1", Title: "Winners Round 2 — Race 1", State: "sent", FpvRaceID: ref(m.Races[3].ID), Pilots: []fpvt.StagePilot{charlie, alpha}},
			{ID: "L1-1", Title: "Losers Round 1 — Race 1", State: "waiting", Pilots: []fpvt.StagePilot{echo, delta}},
			{ID: "GF", Title: "Grand Final", State: "waiting"},
			{ID: "CTA-2", Title: "Chase the Ace 2", State: "void"},
		},
		Standings: []fpvt.StageStanding{{Rank: 1, PilotID: alpha.PilotID, Name: "Alpha", Detail: "Winners"}, {Rank: 2, PilotID: charlie.PilotID, Name: "Charlie"}},
		Diagrams: []fpvt.Diagram{{Edges: []fpvt.DiagramEdge{
			{From: "W1-1", To: "W2-1", Ranks: []int{1, 2}},
			{From: "W1-1", To: "L1-1", Ranks: []int{3}},
			{From: "W2-1", To: "GF", Ranks: []int{1}},
			{From: "L1-1", To: "GF", Ranks: []int{1}},
		}}},
	}}
	return m
}

func TestConvertStage(t *testing.T) {
	ids := newIDs(t)
	s := convert(t, stageMeeting(t), ids, Options{})
	var finals *gfpv.Class
	for i := range s.Classes {
		if s.Classes[i].Name == "Finals" {
			finals = &s.Classes[i]
		}
	}
	if finals == nil || finals.Kind != "bracket" || finals.ConsecutiveLaps != nil {
		t.Fatalf("finals class: %+v", finals)
	}
	wantRank := []gfpv.Rank{
		{PilotID: pilotID(t, s, "Alpha"), Position: 1, Metric: ptr("Winners")},
		{PilotID: pilotID(t, s, "Charlie"), Position: 2},
	}
	if finals.RankingLabel == nil || *finals.RankingLabel != "Standings" || !reflect.DeepEqual(finals.Ranking, wantRank) {
		t.Errorf("standings: %v %s", finals.RankingLabel, js(finals.Ranking))
	}

	heats := map[string]gfpv.Heat{}
	for _, h := range s.Heats {
		heats[h.Name] = h
	}
	w1, w2, l1, gf := heats["Winners Round 1 — Race 1"], heats["Winners Round 2 — Race 1"], heats["Losers Round 1 — Race 1"], heats["Grand Final"]
	if w1.ID == 0 || w2.ID == 0 || l1.ID == 0 || gf.ID == 0 || len(s.Heats) != 6 {
		t.Fatalf("heats: %s", js(s.Heats))
	}
	if w1.Status != "confirmed" || w2.Status != "confirmed" || l1.Status != "projected" || gf.Status != "projected" {
		t.Errorf("statuses: %s %s %s %s", w1.Status, w2.Status, l1.Status, gf.Status)
	}
	seed := func(h gfpv.Heat, pilot string) *gfpv.Seed {
		for _, sl := range h.Slots {
			if sl.PilotID != nil && *sl.PilotID == pilotID(t, s, pilot) {
				return sl.Seed
			}
		}
		t.Fatalf("%s not in %s", pilot, h.Name)
		return nil
	}
	if !reflect.DeepEqual(seed(w2, "Alpha"), &gfpv.Seed{Type: "heat", ID: w1.ID, Rank: 1}) ||
		!reflect.DeepEqual(seed(w2, "Charlie"), &gfpv.Seed{Type: "heat", ID: w1.ID, Rank: 2}) {
		t.Errorf("W2-1 seeds: %s", js(w2.Slots))
	}
	if !reflect.DeepEqual(seed(l1, "Echo (removed)"), &gfpv.Seed{Type: "heat", ID: w1.ID, Rank: 3}) || seed(l1, "Delta") != nil {
		t.Errorf("L1-1 slots: %s", js(l1.Slots))
	}
	for _, sl := range l1.Slots {
		if sl.Freq != nil {
			t.Errorf("a projected heat has no channels: %s", js(l1.Slots))
		}
	}
	wantGF := []gfpv.Slot{
		{Node: 0, Seed: &gfpv.Seed{Type: "heat", ID: w2.ID, Rank: 1}},
		{Node: 1, Seed: &gfpv.Seed{Type: "heat", ID: l1.ID, Rank: 1}},
	}
	if !reflect.DeepEqual(gf.Slots, wantGF) {
		t.Errorf("grand final: %s", js(gf.Slots))
	}

	// L1-1 is sent: the FPVTrackside race takes the projected heat's id.
	m := stageMeeting(t)
	sent := m.Races[3]
	sent.ID, sent.Name, sent.State = "a0000000-0000-0000-0000-000000000009", "Race 2-2", "pending"
	sent.Pilots = []fpvt.RacePilot{{PilotID: m.Stages[0].Races[2].Pilots[0].PilotID}, {PilotID: "p0000000-0000-0000-0000-00000000000d"}}
	m.Races = append(m.Races, sent)
	m.Stages[0].Races[2].State, m.Stages[0].Races[2].FpvRaceID = "sent", &sent.ID
	s = convert(t, m, ids, Options{})
	for _, h := range s.Heats {
		if h.Name == "Losers Round 1 — Race 1" && (h.ID != l1.ID || h.Status != "confirmed") {
			t.Errorf("sent L1-1: id %d (was %d), %s", h.ID, l1.ID, h.Status)
		}
	}
}

func TestConsecutiveLapsSetting(t *testing.T) {
	// The bridge setting wins over the event's PB laps (2 in the fixture).
	s := convert(t, loadMeeting(t), newIDs(t), Options{ConsecutiveLaps: 1})
	tt := s.Classes[0]
	if tt.ConsecutiveLaps == nil || *tt.ConsecutiveLaps != 1 || tt.RankingLabel == nil || *tt.RankingLabel != "Fastest lap" {
		t.Fatalf("time trial with 1 lap: %s", js(tt))
	}
	want := []gfpv.Rank{
		{PilotID: pilotID(t, s, "Bravo"), Position: 1, Metric: ptr("0:18.000")},
		{PilotID: pilotID(t, s, "Alpha"), Position: 2, Metric: ptr("0:19.250")},
	}
	if !reflect.DeepEqual(tt.Ranking, want) {
		t.Errorf("fastest lap ranking:\n got %s\nwant %s", js(tt.Ranking), js(want))
	}
}
