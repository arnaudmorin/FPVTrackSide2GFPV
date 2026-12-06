package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// BindError: FPVTrackside has another event open than the one this race day publishes.
type BindError struct {
	Open  string // event open in FPVTrackside
	Bound string // event this race day publishes
}

func (e *BindError) Error() string {
	return fmt.Sprintf("FPVTrackside has event %q open, but this GFPV race day publishes %q: "+
		"open that event again in FPVTrackside, or choose to publish %q instead (it replaces what is online)",
		e.Open, e.Bound, e.Open)
}

// IDs gives FPVTrackside objects (GUIDs) the stable integer ids GFPV Link wants.
// Numbers are handed out in order of first sight and kept in a small JSON file,
// so a restart of the bridge publishes the same ids again.
//
// The file is also bound to one FPVTrackside event: a snapshot replaces the
// whole GFPV event, so pushing another FPVTrackside event by mistake would wipe it.
type IDs struct {
	FPVTEventID   string                      `json:"fpvt_event_id"`
	FPVTEventName string                      `json:"fpvt_event_name"`
	Kinds         map[string]map[string]int64 `json:"ids"`

	path  string
	dirty bool
}

// LoadIDs reads the state file, or starts an empty one if it doesn't exist.
func LoadIDs(path string) (*IDs, error) {
	ids := &IDs{path: path}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, ids); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if ids.Kinds == nil {
		ids.Kinds = map[string]map[string]int64{}
	}
	return ids, nil
}

// Get returns the id for key within kind (pilot, class, race), allocating the next one if new.
func (s *IDs) Get(kind, key string) int64 {
	m := s.Kinds[kind]
	if m == nil {
		m = map[string]int64{}
		s.Kinds[kind] = m
	}
	if id, ok := m[key]; ok {
		return id
	}
	var max int64
	for _, id := range m {
		if id > max {
			max = id
		}
	}
	m[key] = max + 1
	s.dirty = true
	return max + 1
}

// Link gives key the id of existing key to, if key has none yet and to has one.
// A stage race published before it was sent keeps its heat id once FPVTrackside runs it.
func (s *IDs) Link(kind, key, to string) {
	m := s.Kinds[kind]
	if m == nil {
		return
	}
	if _, ok := m[key]; ok {
		return
	}
	if id, ok := m[to]; ok {
		m[key] = id
		s.dirty = true
	}
}

// Bind ties the state to an FPVTrackside event. It refuses another event unless rebind
// is set, in which case the ids start over for the new event.
func (s *IDs) Bind(eventID, eventName string, rebind bool) error {
	if s.FPVTEventID == eventID {
		if s.FPVTEventName != eventName {
			s.FPVTEventName = eventName
			s.dirty = true
		}
		return nil
	}
	if s.FPVTEventID != "" && !rebind {
		return &BindError{Open: eventName, Bound: s.FPVTEventName}
	}
	s.FPVTEventID, s.FPVTEventName = eventID, eventName
	s.Kinds = map[string]map[string]int64{}
	s.dirty = true
	return nil
}

// Save writes the file if anything changed (write to a temp file, then rename).
func (s *IDs) Save() error {
	if !s.dirty || s.path == "" {
		return nil
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	s.dirty = false
	return nil
}
