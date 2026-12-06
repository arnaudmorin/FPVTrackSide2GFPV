// Package gfpv speaks GFPV Link protocol v2, with the optional 2.1 fields
// (RotorHazard-GFPV-Link docs/protocol.md): the snapshot payload and the push client.
package gfpv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const Protocol = 2

type Snapshot struct {
	Protocol      int     `json:"protocol"`
	PluginVersion string  `json:"plugin_version"`
	Classes       []Class `json:"classes"`
	Pilots        []Pilot `json:"pilots"`
	Heats         []Heat  `json:"heats"`
	Races         []Race  `json:"races"`
	Live          Live    `json:"live"`
}

type Class struct {
	ID           int64   `json:"id"`
	Name         string  `json:"name"`
	Kind         string  `json:"kind"` // qualifier | bracket | other
	Format       *string `json:"format"`
	Order        int64   `json:"order"`
	RankingLabel *string `json:"ranking_label"`
	// ConsecutiveLaps is the N of "best N consecutive laps" (2.1).
	ConsecutiveLaps *int64 `json:"consecutive_laps,omitempty"`
	Ranking         []Rank `json:"ranking"`
}

type Rank struct {
	PilotID  int64   `json:"pilot_id"`
	Position int64   `json:"position"`
	Metric   *string `json:"metric"`
}

type Pilot struct {
	ID       int64   `json:"id"`
	Callsign string  `json:"callsign"`
	Name     *string `json:"name"`
	Color    *string `json:"color"`
}

type Heat struct {
	ID      int64  `json:"id"`
	ClassID *int64 `json:"class_id"`
	Name    string `json:"name"`
	Order   int64  `json:"order"`
	Status  string `json:"status"` // planned | projected | confirmed
	Slots   []Slot `json:"slots"`
}

type Slot struct {
	Node    int64  `json:"node"`
	PilotID *int64 `json:"pilot_id"`
	Freq    *Freq  `json:"freq"`
	Seed    *Seed  `json:"seed"`
}

type Freq struct {
	Label *string `json:"label"`
	MHz   *int64  `json:"mhz"`
}

type Seed struct {
	Type string `json:"type"`
	ID   int64  `json:"id"`
	Rank int64  `json:"rank"`
}

type Race struct {
	ID        int64  `json:"id"`
	HeatID    int64  `json:"heat_id"`
	ClassID   *int64 `json:"class_id"`
	Round     int64  `json:"round"`
	StartedAt *int64 `json:"started_at"`
	// TargetLaps is the lap count that finishes the race; nil = time-based (2.1).
	TargetLaps *int64   `json:"target_laps,omitempty"`
	Results    []Result `json:"results"`
}

type Result struct {
	PilotID   int64   `json:"pilot_id"`
	Position  *int64  `json:"position"`
	Laps      []int64 `json:"laps"`
	TotalMs   *int64  `json:"total_ms"`
	BestLapMs *int64  `json:"best_lap_ms"`
	// HoleshotMs is the time from the start to the first crossing, not in Laps (2.1).
	HoleshotMs *int64 `json:"holeshot_ms,omitempty"`
}

type Live struct {
	CurrentHeatID *int64 `json:"current_heat_id"`
	State         string `json:"state"` // idle | staging | racing | done
	UpdatedAt     *int64 `json:"updated_at"`
	// Race is the race being flown, lap by lap (2.1); nil when none is running.
	Race *LiveRace `json:"race"`
}

// LiveRace is the race in progress, before it has results.
type LiveRace struct {
	HeatID     int64        `json:"heat_id"`
	StartedAt  *int64       `json:"started_at"`
	TargetLaps *int64       `json:"target_laps"`
	Results    []LiveResult `json:"results"`
}

type LiveResult struct {
	PilotID    int64   `json:"pilot_id"`
	HoleshotMs *int64  `json:"holeshot_ms"`
	Laps       []int64 `json:"laps"`
	Finished   bool    `json:"finished"`
}

// LiveDelta is a delta push that only carries the live state.
type LiveDelta struct {
	Protocol      int    `json:"protocol"`
	PluginVersion string `json:"plugin_version"`
	Live          Live   `json:"live"`
}

// Error is a push the server refused or could not take.
type Error struct {
	Status  int    // 0 = the server could not be reached
	Code    string // protocol error code, e.g. bad_token
	Message string
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return "cannot reach GFPV Link: " + e.Message
	}
	s := fmt.Sprintf("GFPV Link answered %d", e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}

// Blocking: the push will keep failing until someone changes the settings
// or the event in the GFPV admin (bad token, unknown event, locked event).
func (e *Error) Blocking() bool {
	return e.Status == 401 || e.Status == 404 || e.Status == 423
}

// Rejected: the server refused this payload; sending it again won't help.
func (e *Error) Rejected() bool {
	return e.Status == 400 || e.Status == 413 || e.Status == 422
}

type Client struct {
	BaseURL string
	Event   string // event slug
	Token   string
	HTTP    *http.Client
}

func NewClient(baseURL, event, token string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Event:   event,
		Token:   token,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

// Health checks the server speaks our protocol.
func (c *Client) Health(ctx context.Context) error {
	var body struct {
		Protocol int    `json:"protocol"`
		Server   string `json:"server"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v2/health", nil, &body); err != nil {
		return err
	}
	if body.Protocol != Protocol {
		return fmt.Errorf("GFPV Link server speaks protocol %d, this bridge speaks %d: update the bridge", body.Protocol, Protocol)
	}
	return nil
}

// EventInfo is the public description of a race day.
type EventInfo struct {
	Slug   string  `json:"slug"`
	Name   string  `json:"name"`
	Date   *string `json:"date"`
	Status string  `json:"status"` // live | locked | archived
}

// EventInfo reads the race day's public page data (no token needed).
func (c *Client) EventInfo(ctx context.Context) (*EventInfo, error) {
	var body struct {
		Event EventInfo `json:"event"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v2/events/"+url.PathEscape(c.Event), nil, &body); err != nil {
		return nil, err
	}
	return &body.Event, nil
}

// PublicURL is the page pilots open.
func (c *Client) PublicURL() string {
	return c.BaseURL + "/e/" + url.PathEscape(c.Event)
}

// PushSnapshot replaces the whole event state on the server and returns the new revision.
func (c *Client) PushSnapshot(ctx context.Context, s *Snapshot) (int64, error) {
	var body struct {
		Revision int64 `json:"revision"`
	}
	path := "/api/v2/events/" + url.PathEscape(c.Event) + "/snapshot"
	if err := c.do(ctx, http.MethodPut, path, s, &body); err != nil {
		return 0, err
	}
	return body.Revision, nil
}

// PushLive sends only the live state (a delta) and returns the new revision.
func (c *Client) PushLive(ctx context.Context, d *LiveDelta) (int64, error) {
	var body struct {
		Revision int64 `json:"revision"`
	}
	path := "/api/v2/events/" + url.PathEscape(c.Event) + "/delta"
	if err := c.do(ctx, http.MethodPost, path, d, &body); err != nil {
		return 0, err
	}
	return body.Revision, nil
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var reader io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return &Error{Message: err.Error()}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		e := &Error{Status: resp.StatusCode}
		var eb struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		if json.Unmarshal(b, &eb) == nil {
			e.Code, e.Message = eb.Error, eb.Message
		}
		return e
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			return fmt.Errorf("unexpected answer from GFPV Link: %w", err)
		}
	}
	return nil
}
