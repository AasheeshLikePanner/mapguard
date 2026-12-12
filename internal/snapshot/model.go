// Package snapshot owns every observation MapGuard takes of AgentWeb's
// public metadata: transport, integrity, coverage and immutable publication.
package snapshot

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// FormatVersion is the snapshot format MapGuard writes and accepts.
const FormatVersion = 1

// EngineVersion identifies the binary that produced a snapshot or report.
const EngineVersion = "mapguard/0.1.0"

// Kind is the closed set of public metadata sources MapGuard reads.
type Kind string

const (
	KindSitesList Kind = "sites-list"
	KindMapDetail Kind = "map-detail"
	KindOpenAPI   Kind = "openapi"
	KindMCPTools  Kind = "mcp-tools"
)

// Source modes recorded in a manifest.
const (
	ModeLive   = "live"
	ModeImport = "import"
)

// Coverage statuses recorded in a manifest.
const (
	CoverageComplete   = "complete"
	CoverageIncomplete = "incomplete"
)

// Per-map coverage statuses.
const (
	MapObserved          = "observed"
	MapAbsentUnconfirmed = "absent-unconfirmed"
	MapAbsentConfirmed   = "absent-confirmed"
	MapMissing           = "missing"
)

// RemovalSeparation is the minimum gap between two 404 observations before
// they count as independent evidence that a map is gone. A closer pair is one
// cached response recorded twice, not two observations.
const RemovalSeparation = time.Second

// Request is the closed set of public metadata reads MapGuard can make. It is
// deliberately not a URL: callers choose a source kind and typed arguments.
type Request struct {
	Kind   Kind
	MapKey string
	Cursor string
	Limit  int
}

func (r Request) String() string {
	switch r.Kind {
	case KindMapDetail:
		return "map-detail " + r.MapKey
	case KindSitesList:
		if r.Cursor == "" {
			return fmt.Sprintf("sites-list limit=%d", r.Limit)
		}
		return fmt.Sprintf("sites-list limit=%d cursor=%s", r.Limit, r.Cursor)
	default:
		return string(r.Kind)
	}
}

// Key indexes a request exactly. Local imports match on it and never guess.
func (r Request) Key() string {
	return strings.Join([]string{string(r.Kind), r.MapKey, r.Cursor, strconv.Itoa(r.Limit)}, "\x00")
}

// Observation is one raw public response plus its provenance.
type Observation struct {
	Kind        Kind      `json:"kind"`
	SourceURL   string    `json:"source_url"`
	Status      int       `json:"status"`
	ContentType string    `json:"content_type"`
	FetchedAt   time.Time `json:"fetched_at"`
	File        string    `json:"file"`
	SHA256      string    `json:"sha256"`
	Bytes       int64     `json:"bytes"`
	Attempts    int       `json:"attempts,omitempty"`
	ETag        string    `json:"etag,omitempty"`
	MapKey      string    `json:"map_key,omitempty"`
	Cursor      string    `json:"cursor,omitempty"`
	Limit       int       `json:"limit,omitempty"`
	Note        string    `json:"note,omitempty"`

	// Payload is the raw response body. It is never stored in the manifest:
	// Publish writes it to File and Load reads it back from disk.
	Payload []byte `json:"-"`
}

// Scope records exactly what a capture asked for.
type Scope struct {
	Maps      []string `json:"maps,omitempty"`
	Scan      bool     `json:"scan,omitempty"`
	Limit     int      `json:"limit,omitempty"`
	MaxMaps   int      `json:"max_maps,omitempty"`
	MaxPages  int      `json:"max_pages,omitempty"`
	Protocols bool     `json:"protocols,omitempty"`
}

// MapCoverage says what a capture established about one requested map key.
type MapCoverage struct {
	MapKey  string `json:"map_key"`
	Status  string `json:"status"`
	Absence int    `json:"absence_observations,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// Coverage states whether a capture is conclusive and why.
type Coverage struct {
	Status    string        `json:"status"`
	Reason    string        `json:"reason,omitempty"`
	Maps      []MapCoverage `json:"maps,omitempty"`
	Anomalies []string      `json:"anomalies,omitempty"`
}

// Manifest is the integrity and provenance record for a snapshot.
type Manifest struct {
	FormatVersion int           `json:"format_version"`
	CaptureID     string        `json:"capture_id"`
	SourceMode    string        `json:"source_mode"`
	Origin        string        `json:"origin,omitempty"`
	EngineVersion string        `json:"engine_version"`
	StartedAt     time.Time     `json:"started_at"`
	EndedAt       time.Time     `json:"ended_at"`
	Scope         Scope         `json:"scope"`
	Observations  []Observation `json:"observations"`
	Coverage      Coverage      `json:"coverage"`
}

// Snapshot is validated, immutable data loaded from disk.
type Snapshot struct {
	Dir      string
	Manifest Manifest
	Raw      map[string][]byte
}

// Payload returns the raw bytes captured for an observation.
func (s Snapshot) Payload(o Observation) []byte { return s.Raw[o.File] }

// ForKind returns the observations of one source kind in manifest order.
func (s Snapshot) ForKind(k Kind) []Observation {
	var out []Observation
	for _, o := range s.Manifest.Observations {
		if o.Kind == k {
			out = append(out, o)
		}
	}
	return out
}

// MapStatus returns the recorded coverage status for a map key.
func (s Snapshot) MapStatus(key string) (MapCoverage, bool) {
	for _, m := range s.Manifest.Coverage.Maps {
		if m.MapKey == key {
			return m, true
		}
	}
	return MapCoverage{}, false
}

// Complete reports whether the capture behind this snapshot was conclusive.
func (s Snapshot) Complete() bool { return s.Manifest.Coverage.Status == CoverageComplete }
