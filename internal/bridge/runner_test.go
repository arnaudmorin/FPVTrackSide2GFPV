package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
)

// fakeFPVT serves testdata/meeting.json, which a test can edit.
type fakeFPVT struct {
	mu      sync.Mutex
	meeting []byte
	stages  []fpvt.Stage // served on /stages when set
	down    bool
}

func (f *fakeFPVT) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		http.Error(w, `{"error":"busy"}`, 503)
		return
	}
	switch {
	case r.URL.Path == "/api/v1/meeting":
		w.Write(f.meeting)
	case f.stages != nil && r.URL.Path == "/api/v1/stages":
		json.NewEncoder(w).Encode(f.stages)
	case f.stages != nil && strings.HasPrefix(r.URL.Path, "/api/v1/stages/"):
		json.NewEncoder(w).Encode(f.stages[0])
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeFPVT) edit(fn func(m *fpvt.Meeting)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var m fpvt.Meeting
	json.Unmarshal(f.meeting, &m)
	fn(&m)
	f.meeting, _ = json.Marshal(m)
}

// fakeGFPV records pushes and answers with a status the test sets.
// A live-only delta is recorded as a snapshot with only Live set, and kind "delta".
type fakeGFPV struct {
	mu     sync.Mutex
	status int
	pushes []gfpv.Snapshot
	kinds  []string
	auth   []string
}

func (g *fakeGFPV) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	kind := ""
	switch {
	case r.Method == http.MethodPut && r.URL.Path == "/api/v2/events/cup-r3/snapshot":
		kind = "snapshot"
	case r.Method == http.MethodPost && r.URL.Path == "/api/v2/events/cup-r3/delta":
		kind = "delta"
	default:
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	var s gfpv.Snapshot
	json.Unmarshal(b, &s)
	g.pushes = append(g.pushes, s)
	g.kinds = append(g.kinds, kind)
	g.auth = append(g.auth, r.Header.Get("Authorization"))
	if g.status != 0 && g.status != 200 {
		w.WriteHeader(g.status)
		w.Write([]byte(`{"error":"x","message":"nope"}`))
		return
	}
	w.Write([]byte(`{"ok":true,"revision":7}`))
}

func (g *fakeGFPV) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.pushes)
}

func setup(t *testing.T) (*Runner, *fakeFPVT, *fakeGFPV, *strings.Builder, *time.Time) {
	t.Helper()
	b, err := os.ReadFile("testdata/meeting.json")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFPVT{meeting: b}
	g := &fakeGFPV{}
	fs, gs := httptest.NewServer(f), httptest.NewServer(g)
	t.Cleanup(fs.Close)
	t.Cleanup(gs.Close)
	logs := &strings.Builder{}
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	r := &Runner{
		FPVT:     fpvt.NewClient(fs.URL),
		GFPV:     gfpv.NewClient(gs.URL, "cup-r3", "secret"),
		IDs:      newIDs(t),
		Options:  Options{PluginVersion: "test"},
		Interval: time.Second,
		Log:      log.New(logs, "", 0),
		Now:      func() time.Time { return now },
	}
	return r, f, g, logs, &now
}

func TestRunnerPushesOnlyChanges(t *testing.T) {
	r, f, g, _, now := setup(t)
	ctx := context.Background()

	if err := r.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if g.count() != 1 {
		t.Fatalf("unchanged meeting pushed %d times, want 1", g.count())
	}
	p := g.pushes[0]
	if p.Protocol != 2 || p.PluginVersion != "test" || g.auth[0] != "Bearer secret" || len(p.Heats) != 4 {
		t.Errorf("push: protocol %d version %q auth %q heats %d", p.Protocol, p.PluginVersion, g.auth[0], len(p.Heats))
	}
	if p.Live.UpdatedAt == nil || *p.Live.UpdatedAt != now.UnixMilli() {
		t.Errorf("updated_at: %v", p.Live.UpdatedAt)
	}

	*now = now.Add(time.Minute)
	f.edit(func(m *fpvt.Meeting) { m.RaceControl.State = "finished" })
	if err := r.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if g.count() != 2 || g.pushes[1].Live.State != "done" || *g.pushes[1].Live.UpdatedAt != now.UnixMilli() {
		t.Errorf("change not pushed: %d pushes", g.count())
	}
	if g.kinds[1] != "delta" || g.pushes[1].Heats != nil || g.pushes[1].PluginVersion != "test" {
		t.Errorf("a live-only change should be a small delta: %s %+v", g.kinds[1], g.pushes[1])
	}

	// Anything else changing sends a whole snapshot again.
	f.edit(func(m *fpvt.Meeting) { m.Pilots[0].Name = "Alpha Prime" })
	if err := r.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if g.count() != 3 || g.kinds[2] != "snapshot" {
		t.Errorf("content change: %d pushes, last %v", g.count(), g.kinds)
	}
}

func TestRunnerPollsFasterDuringRaces(t *testing.T) {
	r, f, _, _, _ := setup(t)
	r.RaceInterval = 50 * time.Millisecond
	r.Interval = time.Hour
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	steps := make(chan StepInfo, 100)
	r.OnStep = func(i StepInfo) { steps <- i }
	go r.Run(ctx)
	for i := 0; i < 3; i++ { // the fixture is racing: polls come every RaceInterval
		select {
		case <-steps:
		case <-ctx.Done():
			t.Fatalf("only %d polls during a race", i)
		}
	}
	f.edit(func(m *fpvt.Meeting) { m.RaceControl.State = "ready" })
	for { // drain until a poll has seen the race end
		select {
		case i := <-steps:
			if i.Snapshot != nil && i.Snapshot.Live.State == "idle" {
				goto ended
			}
		case <-ctx.Done():
			t.Fatal("never left the race")
		}
	}
ended:
	select {
	case <-steps:
		select { // at most one more poll may be in flight
		case <-steps:
			t.Error("still polling fast after the race")
		case <-time.After(200 * time.Millisecond):
		}
	case <-time.After(200 * time.Millisecond):
	}
}

func TestRunnerRetriesNetworkErrors(t *testing.T) {
	r, _, g, _, _ := setup(t)
	g.status = 503
	if err := r.Step(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	g.status = 200
	if err := r.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.count() != 2 {
		t.Errorf("pushes: %d, want a retry", g.count())
	}
	if *g.pushes[0].Live.UpdatedAt != *g.pushes[1].Live.UpdatedAt {
		t.Error("a retry of the same content must keep its updated_at")
	}
}

func TestRunnerRejectedPayloadNotResent(t *testing.T) {
	r, _, g, _, _ := setup(t)
	g.status = 422
	if err := r.Step(context.Background()); err == nil || !strings.Contains(err.Error(), "422") {
		t.Fatalf("err: %v", err)
	}
	r.Step(context.Background())
	if g.count() != 1 {
		t.Errorf("a refused payload was sent %d times", g.count())
	}
}

func TestRunnerBlockedWaitsAMinute(t *testing.T) {
	r, _, g, _, now := setup(t)
	g.status = 401
	if err := r.Step(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	r.Step(context.Background())
	if g.count() != 1 {
		t.Errorf("pushed %d times while blocked", g.count())
	}
	g.status = 200
	*now = now.Add(61 * time.Second)
	if err := r.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.count() != 2 {
		t.Errorf("not retried after a minute: %d", g.count())
	}
}

func TestRunnerFPVTDown(t *testing.T) {
	r, f, g, _, _ := setup(t)
	f.down = true
	err := r.Step(context.Background())
	if err == nil || !strings.Contains(err.Error(), "reading FPVTrackside") {
		t.Fatalf("err: %v", err)
	}
	if g.count() != 0 {
		t.Error("nothing must be pushed when FPVTrackside can't be read")
	}
}

func TestRunnerRefusesOtherEvent(t *testing.T) {
	r, f, g, _, _ := setup(t)
	if err := r.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.edit(func(m *fpvt.Meeting) { m.Event.ID, m.Event.Name = "e-other", "Practice night" })
	err := r.Step(context.Background())
	var be *BindError
	if !errors.As(err, &be) || be.Open != "Practice night" || be.Bound != "GFPV Cup R3" {
		t.Fatalf("err: %v", err)
	}
	if g.count() != 1 {
		t.Error("another event must not be pushed")
	}

	r.RequestRebind()
	if err := r.Step(context.Background()); err != nil {
		t.Fatal(err)
	}
	if g.count() != 2 || r.IDs.FPVTEventName != "Practice night" {
		t.Errorf("rebind: %d pushes, bound to %q", g.count(), r.IDs.FPVTEventName)
	}
}

func TestRunnerReportsSteps(t *testing.T) {
	r, f, _, _, _ := setup(t)
	var got []StepInfo
	r.OnStep = func(i StepInfo) { got = append(got, i) }
	r.Step(context.Background())
	r.Step(context.Background())
	f.down = true
	r.Step(context.Background())
	if len(got) != 3 || !got[0].Published || got[0].Revision != 7 || got[0].Event != "GFPV Cup R3" || got[0].Snapshot == nil {
		t.Fatalf("first step: %+v", got)
	}
	if got[1].Published || got[1].Err != nil || got[1].Snapshot == nil {
		t.Errorf("unchanged step: %+v", got[1])
	}
	var se *StepError
	if !errors.As(got[2].Err, &se) || se.Source != "fpvt" {
		t.Errorf("fpvt down step: %+v", got[2])
	}
}

func TestRunnerKeepsReportingRefusal(t *testing.T) {
	r, _, g, _, _ := setup(t)
	g.status = 422
	r.Step(context.Background())
	if err := r.Step(context.Background()); err == nil {
		t.Error("a refused snapshot must stay reported until the content changes")
	}
}

// A stage race sent while another race runs keeps the id of its projected heat.
func TestRunnerStageRaceSentDuringARace(t *testing.T) {
	r, f, g, _, _ := setup(t)
	ctx := context.Background()
	m := stageMeeting(t)
	f.mu.Lock()
	f.meeting, _ = json.Marshal(m)
	f.stages = m.Stages
	f.mu.Unlock()

	if err := r.Step(ctx); err != nil {
		t.Fatal(err)
	}
	heatID := func(name string) (int64, string) {
		p := g.pushes[len(g.pushes)-1]
		for _, h := range p.Heats {
			if h.Name == name {
				return h.ID, h.Status
			}
		}
		t.Fatalf("no heat %q in %s", name, js(p.Heats))
		return 0, ""
	}
	projected, status := heatID("Losers Round 1 — Race 1")
	if status != "projected" || !r.racing {
		t.Fatalf("first step: %s, racing %v", status, r.racing)
	}

	// Still racing; L1-1 is sent to FPVTrackside.
	sent := m.Races[3]
	sent.ID, sent.Name = "a0000000-0000-0000-0000-000000000009", "Race 2-2"
	f.edit(func(fm *fpvt.Meeting) { fm.Races = append(fm.Races, sent) })
	f.mu.Lock()
	f.stages[0].Races[2].State, f.stages[0].Races[2].FpvRaceID = "sent", &sent.ID
	f.mu.Unlock()
	if err := r.Step(ctx); err != nil {
		t.Fatal(err)
	}
	if id, status := heatID("Losers Round 1 — Race 1"); id != projected || status != "confirmed" {
		t.Errorf("sent L1-1: heat %d %s, want %d confirmed", id, status, projected)
	}
}
