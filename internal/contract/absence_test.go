package contract_test

import (
	"fmt"
	"testing"
	"time"

	"mapguard/internal/contract"
	"mapguard/internal/snapshot"
)

// absenceSnapshot builds an in-memory capture holding one 404 per timestamp.
func absenceSnapshot(times ...time.Time) snapshot.Snapshot {
	s := snapshot.Snapshot{Raw: map[string][]byte{}}
	s.Manifest = snapshot.Manifest{
		FormatVersion: snapshot.FormatVersion,
		CaptureID:     "cap-gone",
		SourceMode:    snapshot.ModeImport,
		EngineVersion: snapshot.EngineVersion,
		Coverage:      snapshot.Coverage{Status: snapshot.CoverageComplete},
	}
	for i, ts := range times {
		file := fmt.Sprintf("raw/404-%d.json", i)
		s.Manifest.Observations = append(s.Manifest.Observations, snapshot.Observation{
			Kind: snapshot.KindMapDetail, Status: 404, MapKey: "gone.example",
			FetchedAt: ts, File: file,
		})
		s.Raw[file] = []byte(`{"error":"not_found"}`)
	}
	return s
}

// TestRemovalNeedsIndependentEvidence guards the rule that a map counts as
// removed only when two 404s are genuinely separate fetches. Counting them
// would let one cached response, recorded twice, confirm a live map was
// deleted.
func TestRemovalNeedsIndependentEvidence(t *testing.T) {
	base := time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		times []time.Time
		want  bool
	}{
		{"a single 404", []time.Time{base}, false},
		{"the same instant recorded twice", []time.Time{base, base}, false},
		{"inside the cache window", []time.Time{base, base.Add(200 * time.Millisecond)}, false},
		{"three duplicates and one refetch", []time.Time{base, base, base, base.Add(65 * time.Second)}, true},
		{"separated refetches", []time.Time{base, base.Add(65 * time.Second)}, true},
		{"separated refetches out of order", []time.Time{base.Add(65 * time.Second), base}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := contract.Normalize(absenceSnapshot(tc.times...))
			abs, ok := c.Absences["gone.example"]
			if !ok {
				t.Fatal("the 404 observations were dropped before the rule ran")
			}
			if abs.Confirmed != tc.want {
				t.Fatalf("Confirmed = %v, want %v", abs.Confirmed, tc.want)
			}
		})
	}
}
