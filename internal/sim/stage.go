package sim

import (
	"sort"
	"strconv"
)

// With 8 pilots or more, the Finals are a stage like FPVTrackside's Seeder runs, in
// races of 4 where places 1–2 go on:
//   - 8 pilots: two semis; places 1–2 go to the final, 3–4 to the losers race;
//   - 16 pilots (16 or more in the event): double elimination, 14 races. Winners
//     rounds 1–3, losers rounds 1–4, then a grand final of the winners final's top 2
//     and the losers final's top 2.
// Its races are sent to FPVTrackside (added to the Finals round) once their line-up
// is known, and the stage is served on GET /api/v1/stages.

type stage struct {
	ID    int
	Name  string
	Round *round
	Races []*stageRace
	Seeds []*pilot
}

type stageRace struct {
	ID, Group, Bracket, Title string
	Round                     int
	From                      []stageSrc // where the seats come from, in seat order
	Race                      *race      // nil until sent
}

type stageSrc struct {
	From string
	Rank int
}

// sr is a stage race: id, round, title, and where its seats come from
// ("W1-1:1" = place 1 of W1-1). Ids starting with L are in the losers bracket.
func sr(id string, round int, title string, from ...string) *stageRace {
	r := &stageRace{ID: id, Round: round, Title: title, Group: "Winners", Bracket: "Winners"}
	if id[0] == 'L' {
		r.Group, r.Bracket = "Losers", "Losers"
	}
	for _, f := range from {
		i := len(f) - 2
		r.From = append(r.From, stageSrc{From: f[:i], Rank: int(f[i+1] - '0')})
	}
	return r
}

func (s *Sim) addStage(top []*pilot) {
	s.addRound("Race", "", "Finals", top, 3, "Winners")
	st := &stage{ID: 1, Name: "Finals", Round: s.rounds[len(s.rounds)-1], Seeds: top}
	if len(top) == 16 {
		st.Races = []*stageRace{
			sr("W1-1", 1, "Winners Round 1 — Race 1"),
			sr("W1-2", 1, "Winners Round 1 — Race 2"),
			sr("W1-3", 1, "Winners Round 1 — Race 3"),
			sr("W1-4", 1, "Winners Round 1 — Race 4"),
			sr("L1-1", 2, "Losers Round 1 — Race 1", "W1-1:3", "W1-2:3", "W1-1:4", "W1-2:4"),
			sr("L1-2", 2, "Losers Round 1 — Race 2", "W1-3:3", "W1-4:3", "W1-3:4", "W1-4:4"),
			sr("W2-1", 2, "Winners Round 2 — Race 1", "W1-1:1", "W1-2:1", "W1-1:2", "W1-2:2"),
			sr("W2-2", 2, "Winners Round 2 — Race 2", "W1-3:1", "W1-4:1", "W1-3:2", "W1-4:2"),
			sr("L2-1", 3, "Losers Round 2 — Race 1", "L1-1:1", "L1-1:2", "W2-2:3", "W2-2:4"),
			sr("L2-2", 3, "Losers Round 2 — Race 2", "L1-2:1", "L1-2:2", "W2-1:3", "W2-1:4"),
			sr("W3-1", 3, "Winners Final", "W2-1:1", "W2-2:1", "W2-1:2", "W2-2:2"),
			sr("L3-1", 4, "Losers Round 3", "L2-1:1", "L2-2:1", "L2-1:2", "L2-2:2"),
			sr("L4-1", 5, "Losers Final", "L3-1:1", "L3-1:2", "W3-1:3", "W3-1:4"),
			sr("GF", 6, "Grand Final", "W3-1:1", "L4-1:1", "W3-1:2", "L4-1:2"),
		}
	} else {
		st.Races = []*stageRace{
			sr("W1-1", 1, "Winners Round 1 — Race 1"),
			sr("W1-2", 1, "Winners Round 1 — Race 2"),
			sr("L1-1", 2, "Losers Round 1 — Race 1", "W1-1:3", "W1-2:3", "W1-1:4", "W1-2:4"),
			sr("W2-1", 2, "Final", "W1-1:1", "W1-2:1", "W1-1:2", "W1-2:2"),
		}
	}
	// Round 1 is seeded and flown straight away: it is the round just added.
	first := s.races[len(s.races)-len(top)/4:]
	for i, r := range first {
		st.Races[i].Race = r
	}
	s.stage = st
}

// stageSend adds to the Finals round every stage race whose line-up is now known.
// It reports whether it sent any.
func (s *Sim) stageSend() bool {
	if s.stage == nil {
		return false
	}
	sent := false
	for _, sr := range s.stage.Races {
		if sr.Race != nil {
			continue
		}
		pilots := s.stageLineup(sr)
		if pilots == nil {
			continue
		}
		r := s.stage.Round
		number := 1
		for _, x := range s.races {
			if x.Round == r {
				number++
			}
		}
		ra := &race{ID: s.guid(), Round: r, Number: number, TargetLaps: 3, Bracket: sr.Bracket, State: "pending"}
		for i, p := range pilots {
			ra.Seats = append(ra.Seats, seat{Pilot: p, Channel: i % len(s.channels)})
		}
		sr.Race = ra
		s.races = append(s.races, ra)
		s.logf("stage: %s → %s", sr.ID, names(pilots))
		sent = true
	}
	return sent
}

// stageLineup: the pilots of a race, or nil while one of its sources isn't finished.
func (s *Sim) stageLineup(sr *stageRace) []*pilot {
	var out []*pilot
	for _, src := range sr.From {
		order := s.stageOrder(src.From)
		if order == nil {
			return nil
		}
		if src.Rank <= len(order) {
			out = append(out, order[src.Rank-1])
		}
	}
	return out
}

func (s *Sim) stageRace(id string) *stageRace {
	for _, sr := range s.stage.Races {
		if sr.ID == id {
			return sr
		}
	}
	return nil
}

// stageOrder: finishing order of a stage race, nil until it is finished.
func (s *Sim) stageOrder(id string) []*pilot {
	sr := s.stageRace(id)
	if sr == nil || sr.Race == nil || sr.Race.State != "finished" {
		return nil
	}
	var out []*pilot
	for _, res := range s.results(sr.Race) {
		out = append(out, res.pilot)
	}
	return out
}

// --- JSON, as FPVTrackside's StageDto ----------------------------------------

type stageSummaryDto struct {
	ID         int     `json:"id"`
	Name       string  `json:"name"`
	Format     string  `json:"format"`
	FormatName string  `json:"formatName"`
	PilotCount int     `json:"pilotCount"`
	RaceCount  int     `json:"raceCount"`
	RacesDone  int     `json:"racesDone"`
	Champion   *string `json:"champion"`
	IsComplete bool    `json:"isComplete"`
}

type stageDto struct {
	stageSummaryDto
	Setup     map[string]any     `json:"setup"`
	Races     []stageRaceDto     `json:"races"`
	Standings []stageStandingDto `json:"standings"`
	Diagrams  []diagramDto       `json:"diagrams"`
}

type stagePilotDto struct {
	PilotID string `json:"pilotId"`
	Name    string `json:"name"`
	Seed    int    `json:"seed"`
	Channel string `json:"channel,omitempty"`
}

type stageRaceDto struct {
	ID          string          `json:"id"`
	Round       int             `json:"round"`
	Group       string          `json:"group"`
	Bracket     string          `json:"bracket"`
	Title       string          `json:"title"`
	State       string          `json:"state"`
	Pilots      []stagePilotDto `json:"pilots"`
	FpvRaceID   *string         `json:"fpvRaceId"`
	FpvRaceName *string         `json:"fpvRaceName"`
}

type stageStandingDto struct {
	Rank    int    `json:"rank"`
	PilotID string `json:"pilotId"`
	Name    string `json:"name"`
	Detail  string `json:"detail"`
	Tied    bool   `json:"tied"`
}

type diagramDto struct {
	Title string           `json:"title"`
	Edges []diagramEdgeDto `json:"edges"`
}

type diagramEdgeDto struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Ranks []int  `json:"ranks"`
}

// Stages is what GET /api/v1/stages/{id} answers now (nil: no stage yet).
func (s *Sim) Stages() []stageDto {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advance(s.simNow())
	if s.stage == nil {
		return []stageDto{}
	}
	st := s.stage
	seed := map[*pilot]int{}
	for i, p := range st.Seeds {
		seed[p] = i + 1
	}
	pdto := func(p *pilot, ch int) stagePilotDto {
		d := stagePilotDto{PilotID: p.ID, Name: p.Name, Seed: seed[p]}
		if ch >= 0 {
			d.Channel = s.channels[ch].Label
		}
		return d
	}
	d := stageDto{
		stageSummaryDto: stageSummaryDto{ID: st.ID, Name: st.Name, Format: "elimination", FormatName: "Elimination", PilotCount: len(st.Seeds), RaceCount: len(st.Races)},
		Setup:           map[string]any{"eliminationType": "single", "pilotsPerRace": 4, "pilotsToAdvance": 2},
		Races:           []stageRaceDto{},
		Standings:       []stageStandingDto{},
		Diagrams:        []diagramDto{{Title: st.Name, Edges: []diagramEdgeDto{}}},
	}
	for _, sr := range st.Races {
		rd := stageRaceDto{ID: sr.ID, Round: sr.Round, Group: sr.Group, Bracket: sr.Bracket, Title: sr.Title, State: "waiting", Pilots: []stagePilotDto{}}
		if r := sr.Race; r != nil {
			id, name := r.ID, raceName(r)
			rd.FpvRaceID, rd.FpvRaceName = &id, &name
			rd.State = map[string]string{"pending": "sent", "running": "running", "finished": "finished"}[r.State]
			if r.State == "finished" {
				d.RacesDone++
				for _, p := range s.stageOrder(sr.ID) {
					rd.Pilots = append(rd.Pilots, pdto(p, -1))
				}
			} else {
				for _, st := range r.Seats {
					rd.Pilots = append(rd.Pilots, pdto(st.Pilot, st.Channel))
				}
			}
		}
		d.Races = append(d.Races, rd)
		// edges: group the sources by race
		ranks := map[string][]int{}
		var froms []string
		for _, src := range sr.From {
			if ranks[src.From] == nil {
				froms = append(froms, src.From)
			}
			ranks[src.From] = append(ranks[src.From], src.Rank)
		}
		for _, f := range froms {
			d.Diagrams[0].Edges = append(d.Diagrams[0].Edges, diagramEdgeDto{From: f, To: sr.ID, Ranks: ranks[f]})
		}
	}

	// Standings: who went furthest first. Each pilot is placed by the last stage race
	// they finished (later race first), then by their place in it; pilots who haven't
	// finished a race follow by seed.
	type standing struct {
		p          *pilot
		race, rank int
		title      string
	}
	var rows []standing
	for _, p := range st.Seeds {
		row := standing{p: p, race: -1}
		for i, sr := range st.Races {
			for k, q := range s.stageOrder(sr.ID) {
				if q == p {
					row.race, row.rank, row.title = i, k, sr.Title
				}
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.race != b.race {
			return a.race > b.race
		}
		if a.race < 0 {
			return seed[a.p] < seed[b.p]
		}
		return a.rank < b.rank
	})
	for i, r := range rows {
		detail := r.title
		if r.race < 0 {
			detail = "Seed " + strconv.Itoa(seed[r.p])
		}
		d.Standings = append(d.Standings, stageStandingDto{Rank: i + 1, PilotID: r.p.ID, Name: r.p.Name, Detail: detail, Tied: r.race < 0})
	}
	last := st.Races[len(st.Races)-1]
	if final := s.stageOrder(last.ID); final != nil {
		d.Champion = &final[0].Name
		d.IsComplete = true
	}
	return []stageDto{d}
}
