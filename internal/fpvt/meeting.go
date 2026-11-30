// Package fpvt reads the open event from FPVTrackside's REST API
// (GET /api/v1/meeting, see FPVTracksideCore documentation/REST_API.md).
//
// Only the fields the bridge uses are declared. Reading needs no sign-in.
package fpvt

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Meeting struct {
	Event         Event        `json:"event"`
	Pilots        []Pilot      `json:"pilots"`
	Rounds        []Round      `json:"rounds"`
	Races         []Race       `json:"races"` // running order
	CurrentRaceID *string      `json:"currentRaceId"`
	RaceControl   *RaceControl `json:"raceControl"`
}

type Event struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	EventType string    `json:"eventType"`
	Laps      int       `json:"laps"`
	PbLaps    int       `json:"pbLaps"`
	Channels  []Channel `json:"channels"`
}

type Channel struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Band      string `json:"band"`
	Number    int    `json:"number"`
	Frequency int    `json:"frequency"`
}

type Pilot struct {
	ID            string `json:"id"`
	Name          string `json:"name"` // callsign as FPVTrackside shows it
	FirstName     string `json:"firstName"`
	LastName      string `json:"lastName"`
	PracticePilot bool   `json:"practicePilot"`
}

type Round struct {
	ID        string `json:"id"`
	Number    int    `json:"number"`
	Name      string `json:"name"` // custom name, if set
	EventType string `json:"eventType"`
	Order     int    `json:"order"`
	Stage     string `json:"stage"` // stage name, if the round belongs to one
}

type Race struct {
	ID          string      `json:"id"`
	RoundID     string      `json:"roundId"`
	RoundNumber int         `json:"roundNumber"`
	RaceNumber  int         `json:"raceNumber"`
	Name        string      `json:"name"`
	EventType   string      `json:"eventType"`
	State       string      `json:"state"` // pending | running | finished
	Start       *time.Time  `json:"start"`
	Bracket     string      `json:"bracket"`
	Pilots      []RacePilot `json:"pilots"`
	Laps        []Lap       `json:"laps"`
	Results     []Result    `json:"results"`
}

type RacePilot struct {
	PilotID string   `json:"pilotId"`
	Name    string   `json:"name"`
	Channel *Channel `json:"channel"`
}

type Lap struct {
	PilotID       string  `json:"pilotId"`
	Number        int     `json:"number"` // 0 = holeshot
	Valid         bool    `json:"valid"`
	LengthSeconds float64 `json:"lengthSeconds"`
}

type Result struct {
	PilotID     string  `json:"pilotId"`
	Name        string  `json:"name"`
	Position    int     `json:"position"`
	Points      int     `json:"points"`
	TimeSeconds float64 `json:"timeSeconds"`
	Dnf         bool    `json:"dnf"`
}

type RaceControl struct {
	State string `json:"state"` // none | ready | starting | running | finished
}

type Client struct {
	BaseURL string // e.g. http://192.168.1.20:8080
	HTTP    *http.Client
}

func NewClient(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		HTTP:    &http.Client{Timeout: 20 * time.Second},
	}
}

// Meeting reads the whole open event: pilots, rounds, races with laps and results.
func (c *Client) Meeting(ctx context.Context) (*Meeting, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/v1/meeting", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		if e.Error != "" {
			return nil, fmt.Errorf("FPVTrackside answered %d: %s", resp.StatusCode, e.Error)
		}
		return nil, fmt.Errorf("FPVTrackside answered %d", resp.StatusCode)
	}
	var m Meeting
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("unexpected answer from FPVTrackside: %w", err)
	}
	if m.Event.ID == "" {
		return nil, fmt.Errorf("FPVTrackside has no event open")
	}
	return &m, nil
}
