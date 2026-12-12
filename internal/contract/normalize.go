package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"mapguard/internal/snapshot"
)

// Normalize turns captured wire responses into observed contracts. It records
// problems instead of guessing: unsupported shapes become UNKNOWN scope.
func Normalize(s snapshot.Snapshot) Contract { return normalizeWith(s, nil) }

// Normalize is Normalize, reusing and populating c's validated map results.
func (c *Cache) Normalize(s snapshot.Snapshot) Contract { return normalizeWith(s, c) }

func normalizeWith(s snapshot.Snapshot, cache *Cache) Contract {
	c := Contract{
		CaptureID:  s.Manifest.CaptureID,
		SourceMode: s.Manifest.SourceMode,
		Origin:     s.Manifest.Origin,
		Complete:   s.Complete(),
		Maps:       map[string]*Map{},
		Absences:   map[string]*Absence{},
		Anomalies:  append([]string(nil), s.Manifest.Coverage.Anomalies...),
	}
	for _, obs := range s.Manifest.Observations {
		data := s.Payload(obs)
		switch obs.Kind {
		case snapshot.KindMapDetail:
			switch obs.Status {
			case 200:
				m, problems := cache.detail(obs, data, c.CaptureID)
				c.Problems = append(c.Problems, problems...)
				if m == nil {
					continue
				}
				if prev, dup := c.Maps[m.Key]; dup {
					if prev.Evidence.SHA256 != m.Evidence.SHA256 {
						c.Problems = append(c.Problems, Problem{MapKey: m.Key,
							Reason: "map observed twice with different content in one capture"})
						continue
					}
					c.Anomalies = append(c.Anomalies, fmt.Sprintf("map %q observed twice identically", m.Key))
					continue
				}
				c.Maps[m.Key] = m
			case 404:
				evidence := evidenceOf(obs, c.CaptureID)
				abs, ok := c.Absences[obs.MapKey]
				if !ok {
					abs = &Absence{}
					c.Absences[obs.MapKey] = abs
				}
				abs.Observations = append(abs.Observations, evidence)
			}
		case snapshot.KindSitesList:
			if obs.Status != 200 {
				continue
			}
			page, problems := normalizePage(obs, data, c.CaptureID)
			c.Problems = append(c.Problems, problems...)
			if page != nil {
				c.Pages = append(c.Pages, *page)
			}
		case snapshot.KindMCPTools:
			if obs.Status != 200 {
				continue
			}
			mcp, problems := normalizeMCP(obs, data, c.CaptureID)
			c.Problems = append(c.Problems, problems...)
			if mcp != nil {
				c.MCP = mcp
			}
		case snapshot.KindOpenAPI:
			if obs.Status != 200 {
				continue
			}
			api, problems := normalizeOpenAPI(obs, data, c.CaptureID)
			c.Problems = append(c.Problems, problems...)
			if api != nil {
				c.OpenAPI = api
			}
		}
	}
	for _, abs := range c.Absences {
		abs.Confirmed = independentObservations(abs.Observations)
	}
	for key := range c.Maps {
		if _, both := c.Absences[key]; both {
			delete(c.Absences, key)
			c.Problems = append(c.Problems, Problem{MapKey: key,
				Reason: "capture contains both a map detail and a 404 for the same key"})
		}
	}
	sortProblems(c.Problems)
	return c
}

type wireMap struct {
	MapKey           Field[string]       `json:"map_key"`
	Host             Field[string]       `json:"host"`
	Name             Field[string]       `json:"name"`
	Version          Field[string]       `json:"version"`
	ActionCount      Field[int]          `json:"action_count"`
	RequiresLogin    Field[bool]         `json:"requires_login"`
	ConnectProviders Field[[]string]     `json:"connect_providers"`
	Partial          Field[bool]         `json:"partial"`
	Actions          Field[[]wireAction] `json:"actions"`
}

type wireAction struct {
	Name         Field[string]      `json:"name"`
	Kind         Field[string]      `json:"kind"`
	Description  Field[string]      `json:"description"`
	AuthProvider Field[string]      `json:"auth_provider"`
	Outcome      Field[wireOutcome] `json:"outcome"`
	Params       Field[[]wireParam] `json:"params"`
}

type wireOutcome struct {
	Status      Field[string] `json:"status"`
	MissingStep Field[string] `json:"missing_step"`
}

type wireParam struct {
	Name        Field[string]          `json:"name"`
	Required    Field[bool]            `json:"required"`
	Description Field[string]          `json:"description"`
	Default     Field[json.RawMessage] `json:"default"`
}

var knownMapFields = map[string]bool{
	"map_key": true, "host": true, "name": true, "category": true,
	"category_label": true, "letter": true, "region": true, "version": true,
	"action_count": true, "requires_login": true, "connect_providers": true,
	"partial": true, "actions": true,
}

func normalizeDetail(obs snapshot.Observation, data []byte, captureID string) (*Map, []Problem) {
	var w wireMap
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, []Problem{{MapKey: obs.MapKey, Reason: fmt.Sprintf("map detail is not a readable contract: %v", err)}}
	}
	if !w.MapKey.Known() || w.MapKey.Value == "" {
		return nil, []Problem{{MapKey: obs.MapKey, Reason: "map detail has no map_key"}}
	}
	if obs.MapKey != "" && w.MapKey.Value != obs.MapKey {
		return nil, []Problem{{MapKey: obs.MapKey,
			Reason: fmt.Sprintf("requested %q but the response describes %q", obs.MapKey, w.MapKey.Value)}}
	}
	m := &Map{
		Key:           w.MapKey.Value,
		Version:       w.Version,
		ActionCount:   w.ActionCount,
		RequiresLogin: w.RequiresLogin,
		Partial:       w.Partial,
		Actions:       map[string]*Action{},
		Evidence:      evidenceOf(obs, captureID),
	}
	var problems []Problem
	if w.ConnectProviders.Known() {
		m.Providers = append([]string(nil), w.ConnectProviders.Value...)
		sort.Strings(m.Providers)
	}
	if !w.Actions.Known() {
		problems = append(problems, Problem{MapKey: m.Key, Reason: "map detail has no actions array"})
		return m, problems
	}
	for _, item := range w.Actions.Value {
		action, probs := normalizeAction(m.Key, item)
		problems = append(problems, probs...)
		if action == nil {
			continue
		}
		if _, dup := m.Actions[action.Name]; dup {
			problems = append(problems, Problem{MapKey: m.Key, Action: action.Name,
				Reason: "duplicate action name in map detail"})
			continue
		}
		m.Actions[action.Name] = action
		m.ActionOrder = append(m.ActionOrder, action.Name)
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err == nil {
		for field := range probe {
			if !knownMapFields[field] {
				m.UnknownFields = append(m.UnknownFields, field)
			}
		}
		sort.Strings(m.UnknownFields)
	}
	return m, problems
}

func normalizeAction(mapKey string, w wireAction) (*Action, []Problem) {
	if !w.Name.Known() || w.Name.Value == "" {
		return nil, []Problem{{MapKey: mapKey, Reason: "action without a name"}}
	}
	action := &Action{
		Name:         w.Name.Value,
		Kind:         w.Kind,
		Description:  w.Description,
		AuthProvider: w.AuthProvider,
		Params:       map[string]*Param{},
	}
	var problems []Problem
	if w.Outcome.Known() {
		status := w.Outcome.Value.Status
		switch {
		case !status.Known():
			problems = append(problems, Problem{MapKey: mapKey, Action: action.Name,
				Reason: "outcome has no status"})
		case status.Value != "partial" && status.Value != "unavailable":
			problems = append(problems, Problem{MapKey: mapKey, Action: action.Name,
				Reason: fmt.Sprintf("unrecognized outcome status %q", status.Value)})
		default:
			action.Outcome = Field[Outcome]{Present: true, Value: Outcome{
				Status:      status.Value,
				MissingStep: w.Outcome.Value.MissingStep,
			}}
		}
	}
	if w.Params.Known() {
		for _, item := range w.Params.Value {
			param, probs := normalizeParam(mapKey, action.Name, item)
			problems = append(problems, probs...)
			if param == nil {
				continue
			}
			if _, dup := action.Params[param.Name]; dup {
				problems = append(problems, Problem{MapKey: mapKey, Action: action.Name, Param: param.Name,
					Reason: "duplicate parameter name in action"})
				continue
			}
			action.Params[param.Name] = param
			action.ParamOrder = append(action.ParamOrder, param.Name)
		}
	}
	return action, problems
}

func normalizeParam(mapKey, action string, w wireParam) (*Param, []Problem) {
	if !w.Name.Known() || w.Name.Value == "" {
		return nil, []Problem{{MapKey: mapKey, Action: action, Reason: "parameter without a name"}}
	}
	param := &Param{
		Name:        w.Name.Value,
		Required:    w.Required,
		Description: w.Description,
	}
	var problems []Problem
	if w.Required.Present && w.Required.Null {
		problems = append(problems, Problem{MapKey: mapKey, Action: action, Param: param.Name,
			Reason: "required flag is null"})
	}
	if w.Default.Present {
		if w.Default.Null {
			param.DefaultNull = true
		} else {
			param.HasDefault = true
			param.Default = append(json.RawMessage(nil), w.Default.Value...)
		}
	}
	return param, problems
}

type wirePage struct {
	Maps Field[[]wireSummary] `json:"maps"`
}

type wireSummary struct {
	MapKey        Field[string]            `json:"map_key"`
	Version       Field[string]            `json:"version"`
	ActionCount   Field[int]               `json:"action_count"`
	RequiresLogin Field[bool]              `json:"requires_login"`
	Partial       Field[bool]              `json:"partial"`
	Actions       Field[[]wireSummaryItem] `json:"actions"`
}

type wireSummaryItem struct {
	Name Field[string] `json:"name"`
}

func normalizePage(obs snapshot.Observation, data []byte, captureID string) (*Page, []Problem) {
	var w wirePage
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, []Problem{{Reason: fmt.Sprintf("sites-list page is not readable: %v", err)}}
	}
	if !w.Maps.Known() {
		return nil, []Problem{{Reason: "sites-list page has no maps array"}}
	}
	page := &Page{
		Evidence: evidenceOf(obs, captureID),
	}
	var problems []Problem
	seen := make(map[string]bool, len(w.Maps.Value))
	for _, item := range w.Maps.Value {
		if !item.MapKey.Known() || item.MapKey.Value == "" {
			problems = append(problems, Problem{Reason: "catalogue row without a map_key"})
			continue
		}
		if seen[item.MapKey.Value] {
			problems = append(problems, Problem{MapKey: item.MapKey.Value,
				Reason: "catalogue page lists the same map twice"})
			continue
		}
		seen[item.MapKey.Value] = true
		summary := Summary{
			Key:           item.MapKey.Value,
			Version:       item.Version,
			ActionCount:   item.ActionCount,
			RequiresLogin: item.RequiresLogin,
			Partial:       item.Partial,
			Evidence:      evidenceOf(obs, captureID),
		}
		if item.Actions.Known() {
			for _, action := range item.Actions.Value {
				if action.Name.Known() {
					summary.Actions = append(summary.Actions, action.Name.Value)
				}
			}
		}
		page.Maps = append(page.Maps, summary)
	}
	return page, problems
}

type wireTool struct {
	Name        Field[string]              `json:"name"`
	Annotations map[string]json.RawMessage `json:"annotations"`
}

func normalizeMCP(obs snapshot.Observation, data []byte, captureID string) (*MCPManifest, []Problem) {
	var tools []wireTool
	shape := "array"
	if err := json.Unmarshal(data, &tools); err != nil {
		var wrapper struct {
			Tools []wireTool `json:"tools"`
		}
		if err2 := json.Unmarshal(data, &wrapper); err2 != nil {
			return nil, []Problem{{Reason: fmt.Sprintf("MCP manifest is neither a tool array nor an object with tools: %v", err)}}
		}
		tools = wrapper.Tools
		shape = "tools"
	}
	manifest := &MCPManifest{Tools: make([]MCPTool, 0, len(tools)), Evidence: evidenceOf(obs, captureID)}
	var problems []Problem
	for _, tool := range tools {
		if !tool.Name.Known() || tool.Name.Value == "" {
			problems = append(problems, Problem{Reason: fmt.Sprintf("MCP %s entry without a usable name", shape)})
			continue
		}
		entry := MCPTool{Name: tool.Name.Value, Annotations: map[string]bool{}}
		for key, raw := range tool.Annotations {
			if string(raw) == "true" {
				entry.Annotations[key] = true
			} else {
				entry.Annotations[key] = false
			}
		}
		manifest.Tools = append(manifest.Tools, entry)
	}
	return manifest, problems
}

func normalizeOpenAPI(obs snapshot.Observation, data []byte, captureID string) (*OpenAPI, []Problem) {
	var doc struct {
		Info struct {
			Title   string `json:"title"`
			Version string `json:"version"`
		} `json:"info"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, []Problem{{Reason: fmt.Sprintf("OpenAPI document is not readable: %v", err)}}
	}
	return &OpenAPI{
		Title:    doc.Info.Title,
		Version:  doc.Info.Version,
		Evidence: evidenceOf(obs, captureID),
	}, nil
}

func evidenceOf(obs snapshot.Observation, captureID string) Evidence {
	return Evidence{
		CaptureID: captureID,
		SHA256:    obs.SHA256,
		FetchedAt: obs.FetchedAt,
	}
}

// independentObservations reports whether the evidence holds two fetches far
// enough apart to be independent. Counting 404s alone would let a single
// cached response, recorded twice, confirm that a live map was deleted.
func independentObservations(obs []Evidence) bool {
	if len(obs) < 2 {
		return false
	}
	earliest, latest := obs[0].FetchedAt, obs[0].FetchedAt
	for _, o := range obs[1:] {
		if o.FetchedAt.Before(earliest) {
			earliest = o.FetchedAt
		}
		if o.FetchedAt.After(latest) {
			latest = o.FetchedAt
		}
	}
	return latest.Sub(earliest) >= snapshot.RemovalSeparation
}

// canonicalDefault normalizes a default value exactly: numbers keep their
// literal via json.Number, so 0 and 0.0 stay different and large integers are
// never rounded through float64.
func canonicalDefault(raw json.RawMessage) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return string(raw)
	}
	out, err := json.Marshal(value)
	if err != nil {
		return string(raw)
	}
	return string(out)
}

func sortProblems(problems []Problem) {
	sort.SliceStable(problems, func(i, j int) bool {
		a, b := problems[i], problems[j]
		if a.MapKey != b.MapKey {
			return a.MapKey < b.MapKey
		}
		if a.Action != b.Action {
			return a.Action < b.Action
		}
		if a.Param != b.Param {
			return a.Param < b.Param
		}
		return a.Reason < b.Reason
	})
}

func dedupeNotes(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, note := range in {
		if seen[note] {
			continue
		}
		seen[note] = true
		out = append(out, note)
	}
	sort.Strings(out)
	return out
}

// pointer builds a JSON pointer for an identity, escaping ~ and /.
func pointer(parts ...string) string {
	var sb strings.Builder
	for _, part := range parts {
		sb.WriteByte('/')
		sb.WriteString(pointerEscape(part))
	}
	return sb.String()
}

func pointerEscape(s string) string {
	s = strings.ReplaceAll(s, "~", "~0")
	return strings.ReplaceAll(s, "/", "~1")
}
