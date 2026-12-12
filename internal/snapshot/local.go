package snapshot

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// ImportIndex is the on-disk index a saved capture ships with. It is exactly
// what MapGuard writes in its own manifest, minus the fields a raw capture
// cannot know, so a recorded index can be imported without touching a network.
type ImportIndex struct {
	FormatVersion int           `json:"format_version"`
	Origin        string        `json:"origin"`
	CapturedAt    time.Time     `json:"captured_at"`
	Note          string        `json:"note,omitempty"`
	Observations  []Observation `json:"observations"`
}

// LocalSource replays a saved capture. It never opens a socket and only answers
// requests that the index records exactly.
type LocalSource struct {
	base    string
	origin  string
	mu      sync.Mutex
	entries map[string][]Observation
	used    map[string]int
}

func NewLocalSource(indexPath string) (*LocalSource, error) {
	blob, err := os.ReadFile(indexPath)
	if err != nil {
		return nil, fmt.Errorf("import: read index: %w", err)
	}
	var idx ImportIndex
	if err := json.Unmarshal(blob, &idx); err != nil {
		return nil, fmt.Errorf("import: %s: decode index: %w", indexPath, err)
	}
	if idx.FormatVersion != FormatVersion {
		return nil, fmt.Errorf("import: %s: unsupported index format version %d", indexPath, idx.FormatVersion)
	}
	base := filepath.Dir(indexPath)
	src := &LocalSource{
		base:    base,
		origin:  idx.Origin,
		entries: make(map[string][]Observation),
		used:    make(map[string]int),
	}
	for _, entry := range idx.Observations {
		if err := validRelFile(entry.File); err != nil {
			return nil, fmt.Errorf("import: %s: %w", indexPath, err)
		}
		data, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(entry.File)))
		if err != nil {
			return nil, fmt.Errorf("import: %s: %w", indexPath, err)
		}
		if err := verifyPayload(entry, data); err != nil {
			return nil, fmt.Errorf("import: %s: %s: %w", indexPath, entry.File, err)
		}
		entry.Payload = data
		key := Request{Kind: entry.Kind, MapKey: entry.MapKey, Cursor: entry.Cursor, Limit: entry.Limit}.Key()
		src.entries[key] = append(src.entries[key], entry)
	}
	return src, nil
}

func (s *LocalSource) SourceMode() string { return ModeImport }

// Origin reports what the index claims: "live" for a saved real capture,
// "synthetic" for a deliberate mutation. Reports surface it verbatim.
func (s *LocalSource) Origin() string { return s.origin }

// MapKeys is the observed scope an imported capture establishes: exactly the
// map details its index records with a 200. A recorded 404 is absence evidence,
// not a requested key, so a deliberate probe cannot make a capture incomplete.
func (s *LocalSource) MapKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{}
	keys := make([]string, 0, len(s.entries))
	for _, list := range s.entries {
		for _, entry := range list {
			if entry.Kind != KindMapDetail || entry.Status != 200 || entry.MapKey == "" || seen[entry.MapKey] {
				continue
			}
			seen[entry.MapKey] = true
			keys = append(keys, entry.MapKey)
		}
	}
	sort.Strings(keys)
	return keys
}

// ExtraObservations returns recorded absence evidence the capture did not
// re-request. A saved 404 is data a comparison may need, so dropping it would
// silently turn "absent, unconfirmed" into "no evidence at all".
func (s *LocalSource) ExtraObservations() []Observation {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Observation
	for key, list := range s.entries {
		for _, entry := range list[s.used[key]:] {
			if entry.Kind == KindMapDetail && entry.Status == 404 {
				out = append(out, entry)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].MapKey != out[j].MapKey {
			return out[i].MapKey < out[j].MapKey
		}
		return out[i].FetchedAt.Before(out[j].FetchedAt)
	})
	return out
}

func (s *LocalSource) Fetch(_ context.Context, r Request) (Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := r.Key()
	list := s.entries[key]
	if len(list) == 0 {
		return Observation{}, fmt.Errorf("import: no observation for %s", r)
	}
	if s.used[key] >= len(list) {
		return Observation{}, fmt.Errorf("import: no further observation for %s", r)
	}
	entry := list[s.used[key]]
	s.used[key]++
	return entry, nil
}
