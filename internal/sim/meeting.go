package sim

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// FPVTrackside writes dates as "yyyy-MM-ddTHH:mm:ss.fffzzz" (Webb/Api/ApiModels.cs).
type fpvtTime time.Time

func (t fpvtTime) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Time(t).Format("2006-01-02T15:04:05.000-07:00"))
}

func ptime(t time.Time) *fpvtTime {
	if t.IsZero() {
		return nil
	}
	ft := fpvtTime(t)
	return &ft
}

type channelDto struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Band      string `json:"band"`
	Number    int    `json:"number"`
	Frequency int    `json:"frequency"`
}

type eventDto struct {
	ID                          string       `json:"id"`
	Name                        string       `json:"name"`
	EventType                   string       `json:"eventType"`
	Laps                        int          `json:"laps"`
	PbLaps                      int          `json:"pbLaps"`
	RaceLengthSeconds           float64      `json:"raceLengthSeconds"`
	MinLapTimeSeconds           float64      `json:"minLapTimeSeconds"`
	PackLimit                   int          `json:"packLimit"`
	PrimaryTimingSystemLocation string       `json:"primaryTimingSystemLocation"`
	RulesLocked                 bool         `json:"rulesLocked"`
	Start                       fpvtTime     `json:"start"`
	Channels                    []channelDto `json:"channels"`
	PilotCount                  int          `json:"pilotCount"`
}

type pilotDto struct {
	ID            string      `json:"id"`
	Name          string      `json:"name"`
	FirstName     string      `json:"firstName"`
	LastName      string      `json:"lastName"`
	DiscordID     string      `json:"discordId"`
	Aircraft      string      `json:"aircraft"`
	CatchPhrase   string      `json:"catchPhrase"`
	PracticePilot bool        `json:"practicePilot"`
	VelocidroneID string      `json:"velocidroneUid"`
	Channel       *channelDto `json:"channel"`
	ExternalID    int         `json:"externalId"`
}

type roundDto struct {
	ID         string  `json:"id"`
	Number     int     `json:"number"`
	Name       *string `json:"name"`
	EventType  string  `json:"eventType"`
	Order      int     `json:"order"`
	Stage      *string `json:"stage"`
	RaceCount  int     `json:"raceCount"`
	ExternalID int     `json:"externalId"`
}

type racePilotDto struct {
	PilotID string      `json:"pilotId"`
	Name    string      `json:"name"`
	Channel *channelDto `json:"channel"`
}

type lapDto struct {
	ID              string   `json:"id"`
	DetectionID     string   `json:"detectionId"`
	PilotID         string   `json:"pilotId"`
	Number          int      `json:"number"`
	Valid           bool     `json:"valid"`
	Start           fpvtTime `json:"start"`
	End             fpvtTime `json:"end"`
	LengthSeconds   float64  `json:"lengthSeconds"`
	RaceTimeSeconds float64  `json:"raceTimeSeconds"`
}

type resultDto struct {
	PilotID      string  `json:"pilotId"`
	Name         string  `json:"name"`
	Position     int     `json:"position"`
	Points       int     `json:"points"`
	LapsFinished int     `json:"lapsFinished"`
	TimeSeconds  float64 `json:"timeSeconds"`
	Dnf          bool    `json:"dnf"`
}

type raceDto struct {
	ID          string         `json:"id"`
	RoundID     string         `json:"roundId"`
	RoundNumber int            `json:"roundNumber"`
	RaceNumber  int            `json:"raceNumber"`
	Name        string         `json:"name"`
	EventType   string         `json:"eventType"`
	State       string         `json:"state"`
	IsCurrent   bool           `json:"isCurrent"`
	Start       *fpvtTime      `json:"start"`
	End         *fpvtTime      `json:"end"`
	TargetLaps  int            `json:"targetLaps"`
	Bracket     string         `json:"bracket"`
	ExternalID  int            `json:"externalId"`
	Pilots      []racePilotDto `json:"pilots"`
	Laps        []lapDto       `json:"laps"`
	Results     []resultDto    `json:"results"`
}

type raceControlDto struct {
	State              string   `json:"state"`
	CanStart           bool     `json:"canStart"`
	RaceControlEnabled bool     `json:"raceControlEnabled"`
	ElapsedSeconds     float64  `json:"elapsedSeconds"`
	CurrentRace        *raceDto `json:"currentRace"`
	NextRace           *raceDto `json:"nextRace"`
}

type meetingDto struct {
	Event         eventDto        `json:"event"`
	Pilots        []pilotDto      `json:"pilots"`
	Rounds        []roundDto      `json:"rounds"`
	Races         []raceDto       `json:"races"`
	CurrentRaceID *string         `json:"currentRaceId"`
	RaceControl   *raceControlDto `json:"raceControl"`
}

func (s *Sim) chDto(i int) *channelDto {
	c := s.channels[i]
	return &channelDto{ID: c.ID, Label: c.Label, Band: "Raceband", Number: c.Number, Frequency: c.MHz}
}

// Meeting is what GET /api/v1/meeting answers now.
func (s *Sim) Meeting() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.simNow()
	s.advance(now)

	m := meetingDto{Pilots: []pilotDto{}, Rounds: []roundDto{}, Races: []raceDto{}}
	m.Event = eventDto{
		ID: s.event.ID, Name: s.event.Name, EventType: "Race", Laps: 3, PbLaps: 2,
		MinLapTimeSeconds: 5, PrimaryTimingSystemLocation: "EndOfLap", Start: fpvtTime(s.event.Start),
		PilotCount: len(s.pilots),
	}
	for i := range s.channels {
		m.Event.Channels = append(m.Event.Channels, *s.chDto(i))
	}
	for _, p := range s.pilots {
		m.Pilots = append(m.Pilots, pilotDto{ID: p.ID, Name: p.Name, FirstName: p.First, LastName: p.Last, Channel: s.chDto(p.Channel)})
	}
	for _, r := range s.rounds {
		rd := roundDto{ID: r.ID, Number: r.Number, EventType: r.EventType, Order: r.Order}
		if r.Name != "" {
			rd.Name = &r.Name
		}
		if r.Stage != "" {
			rd.Stage = &r.Stage
		}
		for _, ra := range s.races {
			if ra.Round == r {
				rd.RaceCount++
			}
		}
		m.Rounds = append(m.Rounds, rd)
	}

	var cur *raceDto
	for i, r := range s.races {
		d := s.raceDto(r, now)
		if i == s.current && !s.done {
			d.IsCurrent = true
		}
		m.Races = append(m.Races, d)
		if d.IsCurrent {
			cur = &m.Races[len(m.Races)-1]
		}
	}
	rc := &raceControlDto{State: "none"}
	if cur != nil {
		id := cur.ID
		m.CurrentRaceID = &id
		rc.State = map[string]string{"ready": "ready", "starting": "starting", "running": "running", "finished": "finished"}[s.phase]
		rc.CanStart = s.phase == "ready"
		if s.phase == "running" {
			rc.ElapsedSeconds = round3(now.Sub(s.phaseAt).Seconds())
		}
		summary := *cur
		summary.Laps, summary.Results = nil, nil
		rc.CurrentRace = &summary
	}
	m.RaceControl = rc
	return m
}

func (s *Sim) raceDto(r *race, now time.Time) raceDto {
	d := raceDto{
		ID: r.ID, RoundID: r.Round.ID, RoundNumber: r.Round.Number, RaceNumber: r.Number,
		Name: raceName(r), EventType: r.Round.EventType, State: r.State,
		Start: ptime(r.Start), TargetLaps: r.TargetLaps, Bracket: r.Bracket,
		Pilots: []racePilotDto{}, Laps: []lapDto{}, Results: []resultDto{},
	}
	if r.State == "finished" {
		d.End = ptime(r.End)
	}
	for _, st := range r.Seats {
		d.Pilots = append(d.Pilots, racePilotDto{PilotID: st.Pilot.ID, Name: st.Pilot.Name, Channel: s.chDto(st.Channel)})
	}
	if r.State == "pending" {
		return d
	}
	elapsed := now.Sub(r.Start).Seconds()
	for _, st := range r.Seats {
		f := r.Flights[st.Pilot.ID]
		for i, l := range f.Laps {
			if l.EndAt > elapsed && r.State == "running" {
				break
			}
			d.Laps = append(d.Laps, lapDto{
				ID:              lapID(r.ID, st.Pilot.ID, i, "l"),
				DetectionID:     lapID(r.ID, st.Pilot.ID, i, "d"),
				PilotID:         st.Pilot.ID,
				Number:          l.Number,
				Valid:           l.Valid,
				Start:           fpvtTime(r.Start.Add(secs(l.EndAt - l.Length))),
				End:             fpvtTime(r.Start.Add(secs(l.EndAt))),
				LengthSeconds:   round3(l.Length),
				RaceTimeSeconds: round3(l.EndAt),
			})
		}
	}
	for _, res := range s.results(r) {
		d.Results = append(d.Results, resultDto{
			PilotID: res.pilot.ID, Name: res.pilot.Name, Position: res.position, Points: res.points,
			LapsFinished: res.laps, TimeSeconds: round3(res.time), Dnf: res.dnf,
		})
	}
	return d
}

func secs(v float64) time.Duration { return time.Duration(v * float64(time.Second)) }

// lapID: stable ids for a lap and its crossing, derived from the race and pilot.
func lapID(raceID, pilotID string, i int, kind string) string {
	return strings.Join([]string{raceID[:8], pilotID[:4], kind, strconv.Itoa(i)}, "-")
}

// Handler serves the parts of FPVTrackside's REST API the bridge uses.
func (s *Sim) Handler() http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /api/v1/meeting", func(w http.ResponseWriter, r *http.Request) {
		write(w, 200, s.Meeting())
	})
	mux.HandleFunc("GET /api/v1/stages", func(w http.ResponseWriter, r *http.Request) {
		var out []stageSummaryDto
		for _, st := range s.Stages() {
			out = append(out, st.stageSummaryDto)
		}
		if out == nil {
			out = []stageSummaryDto{}
		}
		write(w, 200, out)
	})
	mux.HandleFunc("GET /api/v1/stages/{id}", func(w http.ResponseWriter, r *http.Request) {
		for _, st := range s.Stages() {
			if strconv.Itoa(st.ID) == r.PathValue("id") {
				write(w, 200, st)
				return
			}
		}
		write(w, 404, map[string]string{"error": "not_found", "message": "no such stage"})
	})
	mux.HandleFunc("GET /api/v1/{$}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		name := s.event.Name
		s.mu.Unlock()
		write(w, 200, map[string]any{"server": "FPVTrackside simulator (fpvt-sim)", "event": name, "docs": "/api/v1/meeting"})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		write(w, 404, map[string]string{"error": "not_found", "message": "the simulator only serves GET /api/v1/meeting and /api/v1/stages"})
	})
	return mux
}
