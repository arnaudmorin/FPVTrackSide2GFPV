// Package bridge turns an FPVTrackside meeting into a GFPV Link snapshot.
//
// Mapping (FPVTrackside → GFPV Link):
//
//   - pilot            → pilot (callsign = FPVTrackside name; real name only with PublishNames)
//   - stage, or race type for rounds outside a stage → class
//   - race             → heat (its line-up) and, once finished, a race of that heat (its results)
//   - selected race and race-director state → live; a running race's laps → live.race
//   - an elimination stage (Seeder) → a bracket class: its races carry seeds (which place
//     of which race fills each seat), races not sent to FPVTrackside yet are projected
//     heats, and the stage standings are the ranking
//
// FPVTrackside runs each line-up once, so every heat has at most one race.
package bridge

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
)

type Options struct {
	PublishNames  bool   // publish first and last names (off: callsigns only)
	PluginVersion string // sent as plugin_version
	// ConsecutiveLaps is the N of "best N consecutive laps"; 0 = the event's PB laps.
	ConsecutiveLaps int
}

const maxStr = 120

// protocol limits (docs/protocol.md)
const (
	maxSlots   = 16
	maxResults = 16
	maxLaps    = 500
)

// Convert builds the snapshot. It allocates ids in ids; the caller saves them.
// live.updated_at is left nil: the caller stamps it when the content changes.
func Convert(m *fpvt.Meeting, ids *IDs, opt Options) *gfpv.Snapshot {
	c := &converter{m: m, ids: ids, opt: opt, pilots: map[string]*gfpv.Pilot{}}
	return c.run()
}

type converter struct {
	m      *fpvt.Meeting
	ids    *IDs
	opt    Options
	pilots map[string]*gfpv.Pilot // by FPVTrackside pilot id
	order  []string               // pilot ids in order of first sight
}

type classInfo struct {
	key      string
	obj      *gfpv.Class
	races    []*fpvt.Race
	types    map[string]bool
	brackets bool
	stage    *fpvt.Stage // an elimination stage: published as a bracket
}

// stageKey: the id key of a stage race, until FPVTrackside runs it under its own race id.
func stageKey(st *fpvt.Stage, raceID string) string { return fmt.Sprintf("stage:%d:%s", st.ID, raceID) }

func (c *converter) run() *gfpv.Snapshot {
	m := c.m
	practice := map[string]bool{}
	for _, p := range m.Pilots {
		c.pilot(p.ID, p.Name, p.FirstName, p.LastName)
		if p.PracticePilot {
			practice[p.ID] = true
		}
	}

	rounds := map[string]*fpvt.Round{}
	for i := range m.Rounds {
		rounds[m.Rounds[i].ID] = &m.Rounds[i]
	}

	// Classes in running order of their first round.
	sortedRounds := append([]fpvt.Round(nil), m.Rounds...)
	sort.SliceStable(sortedRounds, func(i, j int) bool { return sortedRounds[i].Order < sortedRounds[j].Order })
	classes := map[string]*classInfo{}
	var classOrder []*classInfo
	classFor := func(r *fpvt.Round, race *fpvt.Race) *classInfo {
		key, name, eventType := "type:"+race.EventType, typeName(race.EventType), race.EventType
		if r != nil {
			eventType = r.EventType
			key, name = "type:"+r.EventType, typeName(r.EventType)
			if s := strings.TrimSpace(r.Stage); s != "" {
				key, name = "stage:"+s, s
			}
		}
		ci := classes[key]
		if ci == nil {
			ci = &classInfo{key: key, types: map[string]bool{}, obj: &gfpv.Class{
				ID:   c.ids.Get("class", key),
				Name: clip(name, "Races"),
			}}
			classes[key] = ci
			classOrder = append(classOrder, ci)
		}
		ci.types[eventType] = true
		return ci
	}
	for i := range sortedRounds {
		r := &sortedRounds[i]
		classFor(r, &fpvt.Race{EventType: r.EventType})
	}

	// A stage race already published as a projected heat keeps its id once it is sent.
	for i := range m.Stages {
		for _, sr := range m.Stages[i].Races {
			if sr.FpvRaceID != nil {
				c.ids.Link("race", *sr.FpvRaceID, stageKey(&m.Stages[i], sr.ID))
			}
		}
	}

	snap := &gfpv.Snapshot{
		Protocol:      gfpv.Protocol,
		PluginVersion: c.opt.PluginVersion,
		Classes:       []gfpv.Class{},
		Pilots:        []gfpv.Pilot{},
		Heats:         []gfpv.Heat{},
		Races:         []gfpv.Race{},
	}

	heatOf := map[string]int64{}
	for i := range m.Races {
		race := &m.Races[i]
		ci := classFor(rounds[race.RoundID], race)
		ci.races = append(ci.races, race)
		if isBracket(race.Bracket) {
			ci.brackets = true
		}
		classID := ci.obj.ID
		id := c.ids.Get("race", race.ID)
		heatOf[race.ID] = id

		snap.Heats = append(snap.Heats, gfpv.Heat{
			ID:      id,
			ClassID: &classID,
			Name:    clip(heatName(race, rounds[race.RoundID]), "Race"),
			Order:   int64(i + 1),
			Status:  "confirmed",
			Slots:   c.slots(race),
		})
		switch {
		case race.State == "running":
			// Flown now: its laps go in live.race, so a lap only changes the live part.
		case race.State != "pending" || race.Start != nil:
			snap.Races = append(snap.Races, c.race(race, id, classID))
		}
	}

	for i := range m.Stages {
		st := &m.Stages[i]
		if st.Format != "elimination" || len(st.Races) == 0 {
			continue
		}
		ci := classes["stage:"+strings.TrimSpace(st.Name)]
		if ci == nil { // nothing sent to FPVTrackside yet
			ci = classFor(&fpvt.Round{EventType: "Race", Stage: st.Name}, &fpvt.Race{})
		}
		ci.stage = st
		c.stageHeats(snap, st, ci, heatOf)
	}

	for _, ci := range classOrder {
		if len(ci.races) == 0 && ci.stage == nil {
			continue // a round with no races yet: nothing to show
		}
		ci.obj.Order = int64(len(snap.Classes) + 1)
		ci.obj.Kind = classKind(ci)
		ci.obj.Ranking = []gfpv.Rank{}
		if n := int64(c.consecutiveLaps()); n > 0 && !ci.brackets && ci.stage == nil {
			ci.obj.ConsecutiveLaps = &n
		}
		switch {
		case ci.stage != nil:
			ci.obj.RankingLabel, ci.obj.Ranking = c.standings(ci.stage)
		case !ci.brackets:
			label, ranking := c.ranking(ci, practice)
			ci.obj.RankingLabel, ci.obj.Ranking = label, ranking
		}
		snap.Classes = append(snap.Classes, *ci.obj)
	}

	for _, id := range c.order {
		snap.Pilots = append(snap.Pilots, *c.pilots[id])
	}

	snap.Live = gfpv.Live{State: liveState(m.RaceControl)}
	if m.CurrentRaceID != nil {
		if id, ok := heatOf[*m.CurrentRaceID]; ok {
			snap.Live.CurrentHeatID = &id
		}
	}
	for i := range m.Races {
		race := &m.Races[i]
		if race.State == "running" {
			snap.Live.Race = c.liveRace(race, heatOf[race.ID])
			break
		}
	}
	return snap
}

// liveRace is the running race, lap by lap.
func (c *converter) liveRace(race *fpvt.Race, heatID int64) *gfpv.LiveRace {
	out := &gfpv.LiveRace{HeatID: heatID, TargetLaps: targetLaps(race), Results: []gfpv.LiveResult{}}
	if race.Start != nil && !race.Start.IsZero() {
		ms := race.Start.UnixMilli()
		out.StartedAt = &ms
	}
	laps, holeshots := countedLaps(race)
	for _, pid := range c.lineup(race) {
		r := gfpv.LiveResult{PilotID: c.pilots[pid].ID, Laps: laps[pid], HoleshotMs: holeshots[pid]}
		if r.Laps == nil {
			r.Laps = []int64{}
		}
		if len(r.Laps) > maxLaps {
			r.Laps = r.Laps[:maxLaps]
		}
		r.Finished = out.TargetLaps != nil && int64(len(r.Laps)) >= *out.TargetLaps
		out.Results = append(out.Results, r)
		if len(out.Results) == maxResults {
			break
		}
	}
	return out
}

// lineup: the line-up in order, then anyone with laps or a result who left it.
func (c *converter) lineup(race *fpvt.Race) []string {
	var who []string
	seen := map[string]bool{}
	add := func(pid, name string) {
		if pid == "" || seen[pid] {
			return
		}
		seen[pid] = true
		who = append(who, pid)
		c.pilot(pid, name, "", "")
	}
	for _, rp := range race.Pilots {
		add(rp.PilotID, rp.Name)
	}
	for _, r := range race.Results {
		add(r.PilotID, r.Name)
	}
	for _, l := range race.Laps {
		add(l.PilotID, "")
	}
	return who
}

// targetLaps: FPVTrackside sets a lap count on every race, but only Race types finish on it.
func targetLaps(race *fpvt.Race) *int64 {
	if race.TargetLaps < 1 || (race.EventType != "" && race.EventType != "Race") {
		return nil
	}
	n := int64(race.TargetLaps)
	return &n
}

// pilot registers a pilot (once) and returns its GFPV id.
func (c *converter) pilot(id, callsign, first, last string) int64 {
	if p, ok := c.pilots[id]; ok {
		return p.ID
	}
	p := &gfpv.Pilot{ID: c.ids.Get("pilot", id), Callsign: clip(callsign, "Pilot")}
	if c.opt.PublishNames {
		if n := strings.TrimSpace(strings.TrimSpace(first) + " " + strings.TrimSpace(last)); n != "" {
			s := clip(n, "")
			p.Name = &s
		}
	}
	c.pilots[id] = p
	c.order = append(c.order, id)
	return p.ID
}

func (c *converter) slots(race *fpvt.Race) []gfpv.Slot {
	channelIndex := map[string]int{}
	for i, ch := range c.m.Event.Channels {
		channelIndex[ch.ID] = i
	}
	used := map[int64]bool{}
	slots := []gfpv.Slot{}
	var unplaced []int
	nodes := make([]int64, len(race.Pilots))
	// Node = the channel's position in the event's channel list, like an RH node index.
	for i, rp := range race.Pilots {
		nodes[i] = -1
		if rp.Channel != nil {
			if n, ok := channelIndex[rp.Channel.ID]; ok && !used[int64(n)] {
				nodes[i] = int64(n)
				used[int64(n)] = true
				continue
			}
		}
		unplaced = append(unplaced, i)
	}
	var next int64
	for _, i := range unplaced {
		for used[next] {
			next++
		}
		nodes[i] = next
		used[next] = true
	}
	for i, rp := range race.Pilots {
		if i >= maxSlots {
			break
		}
		pid := c.pilot(rp.PilotID, rp.Name, "", "")
		slot := gfpv.Slot{Node: nodes[i], PilotID: &pid}
		if ch := rp.Channel; ch != nil && (ch.Label != "" || ch.Frequency > 0) {
			f := &gfpv.Freq{}
			if l := strings.TrimSpace(ch.Label); l != "" {
				l = truncate(l, 8)
				f.Label = &l
			}
			if ch.Frequency > 0 {
				mhz := int64(ch.Frequency)
				f.MHz = &mhz
			}
			slot.Freq = f
		}
		slots = append(slots, slot)
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i].Node < slots[j].Node })
	return slots
}

func (c *converter) race(race *fpvt.Race, id, classID int64) gfpv.Race {
	out := gfpv.Race{ID: id, HeatID: id, ClassID: &classID, Round: int64(race.RoundNumber), Results: []gfpv.Result{},
		TargetLaps: targetLaps(race)}
	if race.Start != nil && !race.Start.IsZero() {
		ms := race.Start.UnixMilli()
		out.StartedAt = &ms
	}

	laps, holeshots := countedLaps(race)
	results := map[string]*fpvt.Result{}
	for i := range race.Results {
		results[race.Results[i].PilotID] = &race.Results[i]
	}

	for _, pid := range c.lineup(race) {
		r := gfpv.Result{PilotID: c.pilots[pid].ID, Laps: laps[pid], HoleshotMs: holeshots[pid]}
		if r.Laps == nil {
			r.Laps = []int64{}
		}
		if len(r.Laps) > maxLaps {
			r.Laps = r.Laps[:maxLaps]
		}
		if res := results[pid]; res != nil {
			if !res.Dnf && res.Position > 0 {
				p := int64(res.Position)
				r.Position = &p
			}
			if ms := toMs(res.TimeSeconds); ms > 0 {
				r.TotalMs = &ms
			}
		}
		if best := minLap(r.Laps); best > 0 {
			r.BestLapMs = &best
		}
		out.Results = append(out.Results, r)
	}
	// Finishers by position first, then the others in line-up order.
	sort.SliceStable(out.Results, func(i, j int) bool {
		a, b := out.Results[i].Position, out.Results[j].Position
		if a == nil || b == nil {
			return a != nil && b == nil
		}
		return *a < *b
	})
	if len(out.Results) > maxResults {
		out.Results = out.Results[:maxResults]
	}
	return out
}

// countedLaps: valid laps per pilot in order, in ms, and each pilot's holeshot (lap 0) apart.
func countedLaps(race *fpvt.Race) (map[string][]int64, map[string]*int64) {
	type lap struct {
		n  int
		ms int64
	}
	by := map[string][]lap{}
	holeshots := map[string]*int64{}
	for _, l := range race.Laps {
		if !l.Valid {
			continue
		}
		ms := toMs(l.LengthSeconds)
		if ms <= 0 {
			continue
		}
		if l.Number < 1 {
			holeshots[l.PilotID] = &ms
			continue
		}
		by[l.PilotID] = append(by[l.PilotID], lap{l.Number, ms})
	}
	out := map[string][]int64{}
	for pid, ls := range by {
		sort.SliceStable(ls, func(i, j int) bool { return ls[i].n < ls[j].n })
		for _, l := range ls {
			out[pid] = append(out[pid], l.ms)
		}
	}
	return out, holeshots
}

// ranking for a class that isn't a bracket:
//   - race rounds that award points: total points
//   - otherwise: best N consecutive laps in one race (N = the event's PB laps), like FPVTrackside's PB,
//     then pilots without N laps in a row; ties go by best lap
//
// Practice pilots (not scored in FPVTrackside) are left out.
func (c *converter) ranking(ci *classInfo, practice map[string]bool) (*string, []gfpv.Rank) {
	n := c.consecutiveLaps()
	if n < 1 {
		n = 1
	}
	best := map[string]int64{}    // best n-consecutive total, ms
	bestLap := map[string]int64{} // best single lap, ms
	points := map[string]int{}
	anyPoints := false
	for _, race := range ci.races {
		if race.State == "running" {
			continue // ranked once it's finished: a lap then only changes the live part
		}
		laps, _ := countedLaps(race)
		for pid, laps := range laps {
			if t := bestConsecutive(laps, n); t > 0 && (best[pid] == 0 || t < best[pid]) {
				best[pid] = t
			}
			if l := minLap(laps); l > 0 && (bestLap[pid] == 0 || l < bestLap[pid]) {
				bestLap[pid] = l
			}
		}
		if race.State == "finished" {
			for _, r := range race.Results {
				points[r.PilotID] += r.Points
				if r.Points != 0 {
					anyPoints = true
				}
			}
		}
	}

	byPoints := anyPoints && len(ci.types) == 1 && ci.types["Race"]
	var pids []string
	var label string
	if byPoints {
		label = "Points"
		for pid := range points {
			pids = append(pids, pid)
		}
	} else {
		label = fmt.Sprintf("Best %d consecutive laps", n)
		if n == 1 {
			label = "Fastest lap"
		}
		for pid := range bestLap {
			pids = append(pids, pid)
		}
	}
	// Map iteration order is random: sort by id first so ties come out the same every time.
	sort.Strings(pids)
	sort.SliceStable(pids, func(i, j int) bool {
		a, b := pids[i], pids[j]
		if byPoints && points[a] != points[b] {
			return points[a] > points[b]
		}
		ba, bb := best[a], best[b]
		if ba != bb {
			return ba != 0 && (bb == 0 || ba < bb)
		}
		return !byPoints && bestLap[a] < bestLap[b]
	})

	ranks := []gfpv.Rank{}
	for _, pid := range pids {
		p, ok := c.pilots[pid]
		if !ok || practice[pid] {
			continue
		}
		var metric *string // nil: no N laps in a row yet
		if byPoints {
			metric = ptr(fmt.Sprintf("%d pts", points[pid]))
		} else if best[pid] > 0 {
			metric = ptr(formatMs(best[pid]))
		}
		ranks = append(ranks, gfpv.Rank{PilotID: p.ID, Position: int64(len(ranks) + 1), Metric: metric})
	}
	if len(ranks) == 0 {
		return nil, ranks
	}
	return &label, ranks
}

// consecutiveLaps: the bridge setting, else FPVTrackside's PB laps.
func (c *converter) consecutiveLaps() int {
	if c.opt.ConsecutiveLaps > 0 {
		return c.opt.ConsecutiveLaps
	}
	return c.m.Event.PbLaps
}

func bestConsecutive(laps []int64, n int) int64 {
	var best int64
	for i := 0; i+n <= len(laps); i++ {
		var sum int64
		for _, l := range laps[i : i+n] {
			sum += l
		}
		if best == 0 || sum < best {
			best = sum
		}
	}
	return best
}

// classKind: a Seeder elimination stage is a bracket. Other bracket races are "other":
// the meeting alone doesn't say which heat feeds which, and GFPV Link draws brackets from those seeds.
func classKind(ci *classInfo) string {
	if ci.stage != nil {
		return "bracket"
	}
	if ci.brackets {
		return "other"
	}
	for t := range ci.types {
		if t != "Race" && t != "TimeTrial" {
			return "other"
		}
	}
	return "qualifier"
}

func isBracket(b string) bool {
	return b != "" && !strings.EqualFold(b, "None")
}

func heatName(race *fpvt.Race, r *fpvt.Round) string {
	name := strings.TrimSpace(race.Name)
	if r != nil && strings.TrimSpace(r.Name) != "" {
		name = fmt.Sprintf("%s – Race %d", strings.TrimSpace(r.Name), race.RaceNumber)
	}
	if name == "" {
		name = fmt.Sprintf("Race %d-%d", race.RoundNumber, race.RaceNumber)
	}
	if isBracket(race.Bracket) {
		name += " (" + race.Bracket + ")"
	}
	return name
}

func typeName(t string) string {
	switch t {
	case "Race":
		return "Races"
	case "TimeTrial":
		return "Time trial"
	case "CasualPractice":
		return "Casual practice"
	case "":
		return "Races"
	}
	return t
}

func liveState(rc *fpvt.RaceControl) string {
	if rc == nil {
		return "idle"
	}
	switch rc.State {
	case "starting":
		return "staging"
	case "running":
		return "racing"
	case "finished":
		return "done"
	}
	return "idle"
}

func toMs(seconds float64) int64 {
	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0
	}
	return int64(math.Round(seconds * 1000))
}

func minLap(laps []int64) int64 {
	var m int64
	for _, l := range laps {
		if m == 0 || l < m {
			m = l
		}
	}
	return m
}

// formatMs: 58214 → "0:58.214"
func formatMs(ms int64) string {
	return fmt.Sprintf("%d:%02d.%03d", ms/60000, ms/1000%60, ms%1000)
}

// clip trims, limits to the protocol's 120 characters, and falls back when empty.
func clip(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	return truncate(s, maxStr)
}

func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:max]))
}

func ptr[T any](v T) *T { return &v }
