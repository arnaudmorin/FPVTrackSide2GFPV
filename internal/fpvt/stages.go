package fpvt

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// Stages come from FPVTrackside's Seeder (GET /api/v1/stages and /stages/{id}, see
// FPVTracksideCore Webb/Api/StageModels.cs): double elimination and other formats,
// with every race (sent to FPVTrackside or not yet), standings and the diagram of
// which places go where.

type Stage struct {
	ID         int             `json:"id"`
	Name       string          `json:"name"`
	Format     string          `json:"format"` // elimination | qualifier | mainsprogression | ladder | mains
	FormatName string          `json:"formatName"`
	Champion   *string         `json:"champion"`
	IsComplete bool            `json:"isComplete"`
	Setup      StageSetup      `json:"setup"`
	Races      []StageRace     `json:"races"` // running order
	Standings  []StageStanding `json:"standings"`
	Diagrams   []Diagram       `json:"diagrams"`
}

type StageSetup struct {
	EliminationType string `json:"eliminationType"` // double | single
	PilotsPerRace   int    `json:"pilotsPerRace"`
	PilotsToAdvance int    `json:"pilotsToAdvance"`
}

type StageRace struct {
	ID        string       `json:"id"` // W1-1, L2-1, CTA-1, A:W1-1
	Round     int          `json:"round"`
	Group     string       `json:"group"`
	Bracket   string       `json:"bracket"`
	Title     string       `json:"title"`
	State     string       `json:"state"`  // waiting | ready | sent | running | flown | finished | void
	Pilots    []StagePilot `json:"pilots"` // seat order; finishing order once finished
	FpvRaceID *string      `json:"fpvRaceId"`
}

type StagePilot struct {
	PilotID string `json:"pilotId"`
	Name    string `json:"name"`
	Seed    int    `json:"seed"`
	Channel string `json:"channel"`
}

type StageStanding struct {
	Rank    int    `json:"rank"`
	PilotID string `json:"pilotId"`
	Name    string `json:"name"`
	Detail  string `json:"detail"`
	Tied    bool   `json:"tied"`
}

type Diagram struct {
	Title string        `json:"title"`
	Edges []DiagramEdge `json:"edges"`
}

// DiagramEdge: finishing places Ranks of race From fly in race To.
type DiagramEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Ranks []int  `json:"ranks"`
}

// ErrNoStages: this FPVTrackside has no Seeder (an older build).
var ErrNoStages = errors.New("FPVTrackside has no stages API")

// Stages reads every elimination stage in full. Other formats are left out: GFPV Link
// draws brackets only.
func (c *Client) Stages(ctx context.Context) ([]Stage, error) {
	var list []Stage
	if err := c.get(ctx, "/api/v1/stages", &list); err != nil {
		var se *StatusError
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			return nil, ErrNoStages
		}
		return nil, err
	}
	var out []Stage
	for _, s := range list {
		if s.Format != "elimination" {
			continue
		}
		var full Stage
		if err := c.get(ctx, fmt.Sprintf("/api/v1/stages/%d", s.ID), &full); err != nil {
			return nil, fmt.Errorf("stage %q: %w", s.Name, err)
		}
		out = append(out, full)
	}
	return out, nil
}
