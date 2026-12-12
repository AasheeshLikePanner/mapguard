// Package contract compares publicly observable AgentWeb Action Map
// contracts. It is deterministic and side-effect free: no network, no clock,
// no shared state between runs.
package contract

import (
	"encoding/json"
	"time"
)

// Severity is how much a finding threatens an existing consumer.
type Severity string

const (
	Breaking Severity = "BREAKING"
	Review   Severity = "REVIEW"
	Info     Severity = "INFO"
	Unknown  Severity = "UNKNOWN"
)

func (s Severity) rank() int {
	switch s {
	case Breaking:
		return 0
	case Review:
		return 1
	case Info:
		return 2
	default:
		return 3
	}
}

// Field keeps presence, null and value apart. Absent required flags and
// explicit nulls are evidence, not Go zero values.
type Field[T any] struct {
	Present bool
	Null    bool
	Value   T
}

func (f *Field[T]) UnmarshalJSON(b []byte) error {
	f.Present = true
	if string(b) == "null" {
		f.Null = true
		return nil
	}
	return json.Unmarshal(b, &f.Value)
}

func (f Field[T]) Known() bool { return f.Present && !f.Null }

// Param is a named action input as publicly observed.
type Param struct {
	Name        string
	Required    Field[bool]
	Description Field[string]
	HasDefault  bool
	DefaultNull bool
	Default     json.RawMessage
}

// Outcome is the published ability of an action to finish its job. It is not a
// live receipt.
type Outcome struct {
	Status      string
	MissingStep Field[string]
}

// Action is one named call inside a map.
type Action struct {
	Name         string
	Kind         Field[string]
	Outcome      Field[Outcome]
	AuthProvider Field[string]
	Description  Field[string]
	Params       map[string]*Param
	ParamOrder   []string
}

// Map is one versioned execution contract.
type Map struct {
	Key           string
	Version       Field[string]
	ActionCount   Field[int]
	RequiresLogin Field[bool]
	Partial       Field[bool]
	Providers     []string
	Actions       map[string]*Action
	ActionOrder   []string
	UnknownFields []string
	Evidence      Evidence
}

// Evidence points back to the bytes a claim rests on.
type Evidence struct {
	CaptureID string    `json:"capture_id,omitempty"`
	SHA256    string    `json:"sha256,omitempty"`
	FetchedAt time.Time `json:"fetched_at,omitempty"`
}

// Absence is what a capture established about a map key that returned 404.
type Absence struct {
	Observations []Evidence
	Confirmed    bool
}

// Summary is a catalogue row: what the list surface claims about a map.
type Summary struct {
	Key           string
	Version       Field[string]
	ActionCount   Field[int]
	RequiresLogin Field[bool]
	Partial       Field[bool]
	Actions       []string
	Evidence      Evidence
}

// Page is one catalogue page.
type Page struct {
	Maps     []Summary
	Evidence Evidence
}

// MCPTool is a tool entry from the published MCP manifest.
type MCPTool struct {
	Name        string
	Annotations map[string]bool
}

// MCPManifest is the MCP tool surface.
type MCPManifest struct {
	Tools    []MCPTool
	Evidence Evidence
}

// OpenAPI pins the REST wire contract by version and digest.
type OpenAPI struct {
	Title    string
	Version  string
	Evidence Evidence
}

// Problem is evidence MapGuard could not interpret. Affected scope is UNKNOWN,
// never a silent pass and never a confirmed removal.
type Problem struct {
	MapKey string
	Action string
	Param  string
	Reason string
}

// Contract is every normalized observation from one snapshot.
type Contract struct {
	CaptureID  string
	SourceMode string
	Origin     string
	Complete   bool
	Maps       map[string]*Map
	Absences   map[string]*Absence
	Pages      []Page
	MCP        *MCPManifest
	OpenAPI    *OpenAPI
	Problems   []Problem
	Anomalies  []string
}

// Snippet is bounded, escaped evidence for one side of a finding.
type Snippet struct {
	Pointer   string `json:"pointer,omitempty"`
	JSON      string `json:"json,omitempty"`
	CaptureID string `json:"capture_id,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
}

// Finding is one rule applied to one identity with before/after evidence.
type Finding struct {
	ID          string   `json:"id"`
	RuleID      string   `json:"rule_id"`
	Severity    Severity `json:"severity"`
	MapKey      string   `json:"map_key"`
	Action      string   `json:"action,omitempty"`
	Param       string   `json:"param,omitempty"`
	SourceKind  string   `json:"source_kind"`
	Before      *Snippet `json:"before,omitempty"`
	After       *Snippet `json:"after,omitempty"`
	Explanation string   `json:"explanation"`
	Witness     string   `json:"witness,omitempty"`
}

// ReportCoverage states what was actually comparable.
type ReportCoverage struct {
	MapsCompared  int      `json:"maps_compared"`
	BaseMaps      int      `json:"base_maps"`
	CandidateMaps int      `json:"candidate_maps"`
	Removed       []string `json:"removed,omitempty"`
	Added         []string `json:"added,omitempty"`
	Inconclusive  []string `json:"inconclusive,omitempty"`
	Unknown       bool     `json:"unknown"`
	Notes         []string `json:"notes,omitempty"`
}

// Report is the single model rendered as text or JSON.
type Report struct {
	EngineVersion    string         `json:"engine_version"`
	Command          string         `json:"command"`
	Base             string         `json:"base,omitempty"`
	Candidate        string         `json:"candidate,omitempty"`
	Origin           string         `json:"source_origin,omitempty"`
	SourceMode       string         `json:"source_mode,omitempty"`
	BaseCapture      string         `json:"base_capture,omitempty"`
	CandidateCapture string         `json:"candidate_capture,omitempty"`
	BaseStatus       string         `json:"base_status,omitempty"`
	CandidateStatus  string         `json:"candidate_status,omitempty"`
	Findings         []Finding      `json:"findings"`
	Coverage         ReportCoverage `json:"coverage"`
}

// Policy is the consumer's declared gate.
type Policy struct {
	RequireMaps []string
}
