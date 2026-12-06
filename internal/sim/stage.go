package sim

import (
	"sort"
	"strconv"
)

// With 8 pilots or more, the Finals are a small stage like FPVTrackside's Seeder runs:
// the top 8 fly two semis; places 1–2 of each go to the final, places 3–4 to the
// losers race. Its races are sent to FPVTrackside (added to the Finals round) once
// their line-up is known, and the stage is served on GET /api/v1/stages.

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

func (s *Sim) addStage(top []*pilot) {
	s.addRound("Race", "", "Finals", top, 3, "Winners")
	n := len(s.races)
	st := &stage{ID: 1, Name: "Finals", Round: s.rounds[len(s.rounds)-1], Seeds: top}
	st.Races = []*stageRace{
		{ID: "W1-1", Group: "Winners", Bracket: "Winners", Title: "Winners Round 1 — Race 1", Round: 1, Race: s.races[n-2]},
		{ID: "W1-2", Group: "Winners", Bracket: "Winners", Title: "Winners Round 1 — Race 2", Round: 1, Race: s.races[n-1]},
		{ID: "L1-1", Group: "Losers", Bracket: "Losers", Title: "Losers Round 1 — Race 1", Round: 2,
			From: []stageSrc{{"W1-1", 3}, {"W1-2", 3}, {"W1-1", 4}, {"W1-2", 4}}},
		{ID: "W2-1", Group: "Winners", Bracket: "Winners", Title: "Final", Round: 2,
			From: []stageSrc{{"W1-1", 1}, {"W1-2", 1}, {"W1-1", 2}, {"W1-2", 2}}},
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

	// Standings: the final's order, then the losers race's, then the rest by seed.
	ranked := map[*pilot]bool{}
	add := func(p *pilot, detail string) {
		if ranked[p] {
			return
		}
		ranked[p] = true
		d.Standings = append(d.Standings, stageStandingDto{Rank: len(d.Standings) + 1, PilotID: p.ID, Name: p.Name, Detail: detail})
	}
	final, losers := s.stageOrder("W2-1"), s.stageOrder("L1-1")
	for _, p := range final {
		add(p, "Final")
	}
	for _, p := range losers {
		add(p, "Losers race")
	}
	rest := append([]*pilot(nil), st.Seeds...)
	sort.SliceStable(rest, func(i, j int) bool { return seed[rest[i]] < seed[rest[j]] })
	for _, p := range rest {
		if !ranked[p] {
			d.Standings = append(d.Standings, stageStandingDto{Rank: len(d.Standings) + 1, PilotID: p.ID, Name: p.Name, Detail: "Seed " + strconv.Itoa(seed[p]), Tied: true})
		}
	}
	if final != nil {
		d.Champion = &final[0].Name
		d.IsComplete = true
	}
	return []stageDto{d}
}
