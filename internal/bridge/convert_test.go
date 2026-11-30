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

func ptr[T any](v T) *T { return &v }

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
	// The pending final has no race yet.
	if len(s.Races) != 3 {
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
		PilotID:   pilotID(t, s, "Alpha"),
		Position:  ptr[int64](2),
		Laps:      []int64{20500, 19250, 21000}, // holeshot and invalid lap removed
		TotalMs:   ptr[int64](63850),
		BestLapMs: ptr[int64](19250),
	}
	if len(tt.Results) != 3 || tt.Results[0].PilotID != pilotID(t, s, "Bravo") || !reflect.DeepEqual(tt.Results[1], alpha) {
		t.Errorf("time trial results:\n got %s\nwant [Bravo, %s, Delta]", js(tt.Results), js(alpha))
	}

	r11 := s.Races[1]
	last := r11.Results[len(r11.Results)-1]
	if last.PilotID != pilotID(t, s, "Echo (removed)") || last.Position != nil || last.TotalMs != nil || last.BestLapMs != nil || last.Laps == nil {
		t.Errorf("DNF result: %s", js(last))
	}

	running := s.Races[2]
	if len(running.Results) != 2 || running.Results[0].Position != nil || len(running.Results[0].Laps) != 0 {
		t.Errorf("running race: %s", js(running))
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
	want := `{"protocol":2,"plugin_version":"","classes":[],"pilots":[],"heats":[],"races":[],"live":{"current_heat_id":null,"state":"idle","updated_at":null}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
