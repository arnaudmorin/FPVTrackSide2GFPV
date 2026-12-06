package bridge

import (
	"sort"
	"strings"

	"fpvt2gfpv/internal/fpvt"
	"fpvt2gfpv/internal/gfpv"
)

// stageHeats turns an elimination stage into the bracket GFPV Link draws:
//   - a race already in FPVTrackside: its heat is named after the stage race, and each
//     seat gets the seed it was filled from (place N of race X), from the diagram edges;
//   - a race not sent yet: a projected heat with the pilots known so far and seeds for
//     the others, no channels (they are confirmed once the race is in FPVTrackside).
func (c *converter) stageHeats(snap *gfpv.Snapshot, st *fpvt.Stage, ci *classInfo, heatOf map[string]int64) {
	classID := ci.obj.ID
	heatIndex := map[int64]int{}
	for i, h := range snap.Heats {
		heatIndex[h.ID] = i
	}

	// Heat id of every stage race: the FPVTrackside race's, or its own until it is sent.
	heatID := map[string]int64{}
	finishing := map[string][]string{} // stage race → pilot ids in finishing order
	var live []fpvt.StageRace
	for _, sr := range st.Races {
		if sr.State == "void" {
			continue
		}
		live = append(live, sr)
		if sr.FpvRaceID != nil {
			if id, ok := heatOf[*sr.FpvRaceID]; ok {
				heatID[sr.ID] = id
				continue
			}
		}
		heatID[sr.ID] = c.ids.Get("race", stageKey(st, sr.ID))
	}
	for _, sr := range live {
		if sr.State == "finished" {
			for _, p := range sr.Pilots {
				finishing[sr.ID] = append(finishing[sr.ID], p.PilotID)
			}
		}
	}

	// Where each race's seats come from, in running order of the source, then place.
	order := map[string]int{}
	for i, sr := range live {
		order[sr.ID] = i
	}
	type source struct {
		from string
		rank int
	}
	sources := map[string][]source{}
	for _, d := range st.Diagrams {
		for _, e := range d.Edges {
			if _, ok := heatID[e.From]; !ok {
				continue
			}
			for _, r := range e.Ranks {
				sources[e.To] = append(sources[e.To], source{e.From, r})
			}
		}
	}
	for to := range sources {
		list := sources[to]
		sort.SliceStable(list, func(i, j int) bool {
			if order[list[i].from] != order[list[j].from] {
				return order[list[i].from] < order[list[j].from]
			}
			return list[i].rank < list[j].rank
		})
	}

	seedOf := func(src source) *gfpv.Seed {
		return &gfpv.Seed{Type: "heat", ID: heatID[src.from], Rank: int64(src.rank)}
	}
	// The pilot a source sends, once its race is finished.
	pilotFrom := func(src source) string {
		if f := finishing[src.from]; src.rank >= 1 && src.rank <= len(f) {
			return f[src.rank-1]
		}
		return ""
	}

	next := len(snap.Heats)
	for _, sr := range live {
		id := heatID[sr.ID]
		name := clip(strings.TrimSpace(sr.Title), sr.ID)
		if i, ok := heatIndex[id]; ok {
			// In FPVTrackside: add the seeds to the seats they filled.
			h := &snap.Heats[i]
			h.Name = name
			for _, src := range sources[sr.ID] {
				pid := pilotFrom(src)
				if pid == "" {
					continue
				}
				gid := c.pilots[pid]
				for k := range h.Slots {
					if gid != nil && h.Slots[k].PilotID != nil && *h.Slots[k].PilotID == gid.ID && h.Slots[k].Seed == nil {
						h.Slots[k].Seed = seedOf(src)
						break
					}
				}
			}
			continue
		}

		// Not in FPVTrackside yet: a projected heat.
		next++
		h := gfpv.Heat{ID: id, ClassID: &classID, Name: name, Order: int64(next), Status: "projected", Slots: []gfpv.Slot{}}
		used := map[string]bool{}
		for _, src := range sources[sr.ID] {
			slot := gfpv.Slot{Node: int64(len(h.Slots)), Seed: seedOf(src)}
			if pid := pilotFrom(src); pid != "" {
				p := c.pilot(pid, nameIn(sr, pid), "", "")
				slot.PilotID = &p
				used[pid] = true
			}
			h.Slots = append(h.Slots, slot)
		}
		// Pilots known without a source (seeded from qualifying, or a source we can't see).
		for _, sp := range sr.Pilots {
			if sp.PilotID == "" || used[sp.PilotID] {
				continue
			}
			p := c.pilot(sp.PilotID, sp.Name, "", "")
			placed := false
			for k := range h.Slots {
				if h.Slots[k].PilotID == nil {
					h.Slots[k].PilotID = &p
					placed = true
					break
				}
			}
			if !placed {
				h.Slots = append(h.Slots, gfpv.Slot{Node: int64(len(h.Slots)), PilotID: &p})
			}
		}
		if len(h.Slots) > maxSlots {
			h.Slots = h.Slots[:maxSlots]
		}
		snap.Heats = append(snap.Heats, h)
	}
}

func nameIn(sr fpvt.StageRace, pid string) string {
	for _, p := range sr.Pilots {
		if p.PilotID == pid {
			return p.Name
		}
	}
	return ""
}

// standings: the stage's running order (final standings once complete).
func (c *converter) standings(st *fpvt.Stage) (*string, []gfpv.Rank) {
	ranks := []gfpv.Rank{}
	seen := map[int64]bool{}
	for _, s := range st.Standings {
		if s.PilotID == "" || s.Rank < 1 {
			continue
		}
		id := c.pilot(s.PilotID, s.Name, "", "")
		if seen[id] {
			continue
		}
		seen[id] = true
		r := gfpv.Rank{PilotID: id, Position: int64(s.Rank)}
		if d := strings.TrimSpace(s.Detail); d != "" {
			d = clip(d, "")
			r.Metric = &d
		}
		ranks = append(ranks, r)
	}
	if len(ranks) == 0 {
		return nil, ranks
	}
	label := "Standings"
	return &label, ranks
}
