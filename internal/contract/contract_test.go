package contract_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"mapguard/internal/contract"
	"mapguard/internal/snapshot"
)

type wireOutcome struct {
	Status      string `json:"status"`
	MissingStep string `json:"missing_step,omitempty"`
}

type wireAction struct {
	Name         string           `json:"name"`
	Kind         string           `json:"kind,omitempty"`
	Description  string           `json:"description,omitempty"`
	AuthProvider string           `json:"auth_provider,omitempty"`
	Outcome      *wireOutcome     `json:"outcome,omitempty"`
	Params       []map[string]any `json:"params,omitempty"`
}

func doc(key, version string, partial bool, actions ...wireAction) string {
	body := map[string]any{
		"map_key": key, "host": key, "name": key, "version": version,
		"action_count": len(actions), "requires_login": false,
		"connect_providers": []string{}, "partial": partial, "actions": actions,
	}
	blob, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return string(blob)
}

func param(name string, required ...bool) map[string]any {
	m := map[string]any{"name": name}
	if len(required) > 0 {
		m["required"] = required[0]
	}
	return m
}

func paramDefault(name, def string, required ...bool) map[string]any {
	m := param(name, required...)
	m["default"] = json.RawMessage(def)
	return m
}

// snap builds an in-memory snapshot, so comparator tests need no disk or network.
func snap(origin, coverage string, details map[string]string) snapshot.Snapshot {
	m := snapshot.Manifest{
		FormatVersion: snapshot.FormatVersion,
		CaptureID:     "cap-" + origin,
		SourceMode:    snapshot.ModeImport,
		Origin:        origin,
		EngineVersion: snapshot.EngineVersion,
		Coverage:      snapshot.Coverage{Status: coverage},
	}
	raw := map[string][]byte{}
	keys := make([]string, 0, len(details))
	for key := range details {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for i, key := range keys {
		payload := []byte(details[key])
		sum := sha256.Sum256(payload)
		file := fmt.Sprintf("raw/%06d.json", i+1)
		m.Observations = append(m.Observations, snapshot.Observation{
			Kind: snapshot.KindMapDetail, Status: 200, MapKey: key, File: file,
			SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(payload)),
			SourceURL: "https://mcp.agentweb.us/api/sites/" + key,
			FetchedAt: time.Unix(0, 0).UTC(),
		})
		raw[file] = payload
	}
	return snapshot.Snapshot{Dir: "/snapshots/" + origin, Manifest: m, Raw: raw}
}

func one(origin, detail string) snapshot.Snapshot {
	return snap(origin, snapshot.CoverageComplete, map[string]string{"m.com": detail})
}

func rules(report contract.Report) map[string]contract.Finding {
	out := map[string]contract.Finding{}
	for _, finding := range report.Findings {
		out[finding.RuleID] = finding
	}
	return out
}

func wantRule(t *testing.T, report contract.Report, rule string, severity contract.Severity) contract.Finding {
	t.Helper()
	finding, ok := rules(report)[rule]
	if !ok {
		t.Fatalf("missing rule %s; got %v", rule, keysOf(report))
	}
	if finding.Severity != severity {
		t.Fatalf("%s severity = %s, want %s", rule, finding.Severity, severity)
	}
	return finding
}

func wantNoRule(t *testing.T, report contract.Report, rule string) {
	t.Helper()
	if _, ok := rules(report)[rule]; ok {
		t.Fatalf("unexpected rule %s in %v", rule, keysOf(report))
	}
}

func keysOf(report contract.Report) []string {
	out := make([]string, 0, len(report.Findings))
	for _, finding := range report.Findings {
		out = append(out, string(finding.Severity)+":"+finding.RuleID)
	}
	sort.Strings(out)
	return out
}

func TestRuleMatrix(t *testing.T) {
	a := func(name string, mutate func(*wireAction)) wireAction {
		action := wireAction{Name: name, Kind: "read"}
		if mutate != nil {
			mutate(&action)
		}
		return action
	}
	read := doc("m.com", "1.0.0", false, a("thing", nil))
	write := doc("m.com", "1.0.0", false, a("thing", func(x *wireAction) { x.Kind = "write" }))
	withParam := func(params ...map[string]any) string {
		return doc("m.com", "1.0.0", false, a("thing", func(x *wireAction) { x.Params = params }))
	}

	tests := []struct {
		name     string
		base     string
		cand     string
		rule     string
		severity contract.Severity
	}{
		{"action removed", read, doc("m.com", "1.0.0", false), contract.RuleActionRemoved, contract.Breaking},
		{"action added", doc("m.com", "1.0.0", false), doc("m.com", "1.0.0", false, a("thing", nil), a("extra", nil)), contract.RuleActionAdded, contract.Info},
		{"param added required", withParam(), withParam(param("region", true)), contract.RuleParamRequiredAdded, contract.Breaking},
		{"param added optional", withParam(), withParam(param("region", false)), contract.RuleParamOptionalAdded, contract.Info},
		{"param added flag absent", withParam(), withParam(param("region")), contract.RuleParamRequiredUnknown, contract.Unknown},
		{"optional to required", withParam(param("q", false)), withParam(param("q", true)), contract.RuleParamOptionalToRequired, contract.Breaking},
		{"required to optional", withParam(param("q", true)), withParam(param("q", false)), contract.RuleParamRequiredToOptional, contract.Info},
		{"param removed", withParam(param("q", true), param("keep", true)), withParam(param("keep", true)), contract.RuleParamRemoved, contract.Breaking},
		{"default added", withParam(param("q", true)), withParam(paramDefault("q", "10", true)), contract.RuleParamDefaultAdded, contract.Review},
		{"default removed", withParam(paramDefault("q", "10", true)), withParam(param("q", true)), contract.RuleParamDefaultRemoved, contract.Review},
		{"default changed", withParam(paramDefault("q", "10", true)), withParam(paramDefault("q", "20", true)), contract.RuleParamDefaultChanged, contract.Review},
		{"read to write", read, write, contract.RuleActionKindReadToWrite, contract.Breaking},
		{"write to read", write, read, contract.RuleActionKindWriteToRead, contract.Review},
		{"auth added", read, doc("m.com", "1.0.0", false, a("thing", func(x *wireAction) { x.AuthProvider = "new-provider" })), contract.RuleActionAuthAddedOrChanged, contract.Breaking},
		{"auth changed", doc("m.com", "1.0.0", false, a("thing", func(x *wireAction) { x.AuthProvider = "old" })), doc("m.com", "1.0.0", false, a("thing", func(x *wireAction) { x.AuthProvider = "new" })), contract.RuleActionAuthAddedOrChanged, contract.Breaking},
		{"auth removed", doc("m.com", "1.0.0", false, a("thing", func(x *wireAction) { x.AuthProvider = "old" })), read, contract.RuleActionAuthRemoved, contract.Review},
		{"login flag changed", doc("m.com", "1.0.0", false, a("thing", nil)), strings.Replace(read, `"requires_login":false`, `"requires_login":true`, 1), contract.RuleMapLoginChanged, contract.Review},
		{"providers changed", read, strings.Replace(read, `"connect_providers":[]`, `"connect_providers":["p"]`, 1), contract.RuleMapProvidersChanged, contract.Review},
		{"partial changed", read, strings.Replace(read, `"partial":false`, `"partial":true`, 1), contract.RuleMapPartialChanged, contract.Review},
		{"outcome worsened", doc("m.com", "1.0.0", true, a("thing", func(x *wireAction) { x.Outcome = &wireOutcome{Status: "partial", MissingStep: "pay"} })), doc("m.com", "1.0.0", true, a("thing", func(x *wireAction) { x.Outcome = &wireOutcome{Status: "unavailable"} })), contract.RuleOutcomeWorsened, contract.Breaking},
		{"outcome improved", doc("m.com", "1.0.0", true, a("thing", func(x *wireAction) { x.Outcome = &wireOutcome{Status: "unavailable"} })), doc("m.com", "1.0.0", true, a("thing", func(x *wireAction) { x.Outcome = &wireOutcome{Status: "partial", MissingStep: "pay"} })), contract.RuleOutcomeImproved, contract.Info},
		{"missing step changed", doc("m.com", "1.0.0", true, a("thing", func(x *wireAction) { x.Outcome = &wireOutcome{Status: "partial", MissingStep: "pay"} })), doc("m.com", "1.0.0", true, a("thing", func(x *wireAction) { x.Outcome = &wireOutcome{Status: "partial", MissingStep: "ship"} })), contract.RuleOutcomeMissingStepChange, contract.Review},
		{"version changed", read, doc("m.com", "1.1.0", false, a("thing", nil)), contract.RuleMapVersionChanged, contract.Info},
		{"description changed", read, doc("m.com", "1.0.0", false, a("thing", func(x *wireAction) { x.Description = "new words" })), contract.RuleDescriptionChanged, contract.Info},
		{"unknown field added", read, strings.Replace(read, `"actions":`, `"new_field":1,"actions":`, 1), contract.RuleMapUnknownField, contract.Info},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report := contract.Check(one("base", tc.base), one("cand", tc.cand), contract.Policy{})
			wantRule(t, report, tc.rule, tc.severity)
		})
	}
}

func TestRequiredParamAddedHasOmissionWitness(t *testing.T) {
	base := doc("m.com", "1.0.0", false, wireAction{Name: "search", Kind: "read",
		Params: []map[string]any{param("query", true)}})
	cand := doc("m.com", "1.0.0", false, wireAction{Name: "search", Kind: "read",
		Params: []map[string]any{param("query", true), param("region", true)}})
	report := contract.Check(one("base", base), one("cand", cand), contract.Policy{})
	finding := wantRule(t, report, contract.RuleParamRequiredAdded, contract.Breaking)
	if !strings.Contains(finding.Witness, "{query: <query>}") || !strings.Contains(finding.Witness, "omits region") {
		t.Fatalf("witness = %q", finding.Witness)
	}
	if finding.After == nil || finding.After.Pointer != "/actions/search/params/region" {
		t.Fatalf("after evidence = %+v", finding.After)
	}
}

func TestRemovedParamWitnessAndNoRenameInference(t *testing.T) {
	base := doc("m.com", "1.0.0", false, wireAction{Name: "search", Kind: "read",
		Params: []map[string]any{param("query", true), param("colour", true)}})
	cand := doc("m.com", "1.0.0", false, wireAction{Name: "search", Kind: "read",
		Params: []map[string]any{param("query", true), param("color", true)}})
	report := contract.Check(one("base", base), one("cand", cand), contract.Policy{})
	removed := wantRule(t, report, contract.RuleParamRemoved, contract.Breaking)
	if !strings.Contains(removed.Witness, "{colour: <colour>}") {
		t.Fatalf("witness = %q", removed.Witness)
	}
	added := wantRule(t, report, contract.RuleParamRequiredAdded, contract.Breaking)
	if added.Param != "color" {
		t.Fatalf("added param = %q", added.Param)
	}
}

// TestLongDescriptionEvidenceShowsTheDifference guards the report itself:
// truncating both sides at the same offset would render a real change as two
// identical snippets.
func TestLongDescriptionEvidenceShowsTheDifference(t *testing.T) {
	shared := strings.Repeat("long shared contract prose that fills the bounded snippet window. ", 12)
	base := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read", Description: shared + "Original tail."})
	cand := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read", Description: shared + "Mutated tail."})

	report := contract.Check(one("base", base), one("cand", cand), contract.Policy{})
	finding := wantRule(t, report, contract.RuleDescriptionChanged, contract.Info)
	if finding.Before.JSON == finding.After.JSON {
		t.Fatalf("before and after evidence are identical, so the change is invisible:\n%s", finding.Before.JSON)
	}
	if !strings.Contains(finding.Before.JSON, "Original tail.") {
		t.Fatalf("before snippet lost the differing text: %q", finding.Before.JSON)
	}
	if !strings.Contains(finding.After.JSON, "Mutated tail.") {
		t.Fatalf("after snippet lost the differing text: %q", finding.After.JSON)
	}
	if len(finding.Before.JSON) > 400 || len(finding.After.JSON) > 400 {
		t.Fatalf("snippet is not bounded: %d and %d bytes", len(finding.Before.JSON), len(finding.After.JSON))
	}
}

func TestIdenticalAndReorderProduceNoFindings(t *testing.T) {
	base := doc("m.com", "1.0.0", false,
		wireAction{Name: "a", Kind: "read", Params: []map[string]any{param("x", true), param("y")}},
		wireAction{Name: "b", Kind: "write"})
	reordered := doc("m.com", "1.0.0", false,
		wireAction{Name: "b", Kind: "write"},
		wireAction{Name: "a", Kind: "read", Params: []map[string]any{param("y"), param("x", true)}})
	if report := contract.Check(one("base", base), one("cand", base), contract.Policy{}); len(report.Findings) != 0 {
		t.Fatalf("identical snapshots produced %v", keysOf(report))
	}
	report := contract.Check(one("base", base), one("cand", reordered), contract.Policy{})
	if len(report.Findings) != 0 || report.Coverage.Unknown {
		t.Fatalf("reorder produced %v (unknown=%t)", keysOf(report), report.Coverage.Unknown)
	}
}

func TestPresenceIsNotValue(t *testing.T) {
	absent := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Params: []map[string]any{param("q")}})
	explicitFalse := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Params: []map[string]any{param("q", false)}})
	report := contract.Check(one("base", absent), one("cand", explicitFalse), contract.Policy{})
	if len(report.Findings) != 0 {
		t.Fatalf("unknown-to-optional change produced %v", keysOf(report))
	}

	nullRequired := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Params: []map[string]any{{"name": "q", "required": nil}}})
	report = contract.Check(one("base", absent), one("cand", nullRequired), contract.Policy{})
	wantRule(t, report, contract.RuleContractUnsupported, contract.Unknown)
}

func TestNumericDefaultsAreComparedLosslessly(t *testing.T) {
	big := "9007199254740993"
	near := "9007199254740992"
	base := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Params: []map[string]any{paramDefault("offset", big)}})
	same := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Params: []map[string]any{paramDefault("offset", big)}})
	nearby := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Params: []map[string]any{paramDefault("offset", near)}})

	if report := contract.Check(one("base", base), one("cand", same), contract.Policy{}); len(report.Findings) != 0 {
		t.Fatalf("identical large defaults produced %v", keysOf(report))
	}
	report := contract.Check(one("base", base), one("cand", nearby), contract.Policy{})
	finding := wantRule(t, report, contract.RuleParamDefaultChanged, contract.Review)
	if !strings.Contains(finding.Before.JSON, big) {
		t.Fatalf("large integer default was rounded: %q", finding.Before.JSON)
	}
	zero := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Params: []map[string]any{paramDefault("offset", "0")}})
	floatZero := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Params: []map[string]any{paramDefault("offset", "0.0")}})
	report = contract.Check(one("base", zero), one("cand", floatZero), contract.Policy{})
	wantRule(t, report, contract.RuleParamDefaultChanged, contract.Review)
}

func TestUnsupportedShapesAreUnknownNotGreen(t *testing.T) {
	base := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read"})

	t.Run("unknown outcome status", func(t *testing.T) {
		cand := doc("m.com", "1.0.0", true, wireAction{Name: "a", Kind: "read",
			Outcome: &wireOutcome{Status: "maybe"}})
		report := contract.Check(one("base", base), one("cand", cand), contract.Policy{})
		wantRule(t, report, contract.RuleContractUnsupported, contract.Unknown)
		if !report.Coverage.Unknown {
			t.Fatal("unknown evidence produced a conclusive report")
		}
	})
	t.Run("missing map key", func(t *testing.T) {
		cand := `{"version":"1.0.0","actions":[]}`
		report := contract.Check(one("base", base), one("cand", cand), contract.Policy{})
		wantRule(t, report, contract.RuleContractUnsupported, contract.Unknown)
	})
	t.Run("duplicate action names", func(t *testing.T) {
		cand := doc("m.com", "1.0.0", false,
			wireAction{Name: "a", Kind: "read"}, wireAction{Name: "a", Kind: "write"})
		report := contract.Check(one("base", base), one("cand", cand), contract.Policy{})
		wantRule(t, report, contract.RuleContractUnsupported, contract.Unknown)
	})
	t.Run("duplicate parameter names", func(t *testing.T) {
		cand := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
			Params: []map[string]any{param("q", true), param("q", false)}})
		report := contract.Check(one("base", base), one("cand", cand), contract.Policy{})
		wantRule(t, report, contract.RuleContractUnsupported, contract.Unknown)
	})
	t.Run("map detail is not json", func(t *testing.T) {
		report := contract.Check(one("base", base), one("cand", "<html>captive portal</html>"), contract.Policy{})
		wantRule(t, report, contract.RuleContractUnsupported, contract.Unknown)
	})
}

func TestMapRemovalNeedsConfirmation(t *testing.T) {
	base := one("base", doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read"}))
	first := time.Date(2026, 12, 12, 18, 0, 0, 0, time.UTC)

	single := snap("cand", snapshot.CoverageComplete, nil)
	single.Manifest.Observations = append(single.Manifest.Observations, snapshot.Observation{
		Kind: snapshot.KindMapDetail, Status: 404, MapKey: "m.com",
		File: "raw/404.json", SHA256: strings.Repeat("a", 64), Bytes: 21,
		FetchedAt: first,
	})
	single.Raw["raw/404.json"] = []byte(`{"error":"not_found"}`)
	report := contract.Check(base, single, contract.Policy{})
	wantRule(t, report, contract.RuleMapAbsenceUnconfirmed, contract.Unknown)
	wantNoRule(t, report, contract.RuleMapRemoved)
	if !report.Coverage.Unknown {
		t.Fatal("a single 404 concluded a removal")
	}

	confirmed := single
	confirmed.Manifest.Observations = append(confirmed.Manifest.Observations, snapshot.Observation{
		Kind: snapshot.KindMapDetail, Status: 404, MapKey: "m.com",
		File: "raw/404b.json", SHA256: strings.Repeat("b", 64), Bytes: 21,
		FetchedAt: first.Add(time.Minute),
	})
	confirmed.Raw = map[string][]byte{
		"raw/404.json":  []byte(`{"error":"not_found"}`),
		"raw/404b.json": []byte(`{"error":"not_found"}`),
	}
	report = contract.Check(base, confirmed, contract.Policy{})
	wantRule(t, report, contract.RuleMapRemoved, contract.Breaking)
	if report.Coverage.Unknown {
		t.Fatalf("confirmed removal was inconclusive: %v", report.Coverage.Notes)
	}
}

func TestIncompleteCandidateNeverReportsRemoval(t *testing.T) {
	base := one("base", doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read"}))
	cand := snap("cand", snapshot.CoverageIncomplete, nil)
	cand.Manifest.Coverage.Reason = "network disappeared mid-capture"
	report := contract.Check(base, cand, contract.Policy{})
	wantNoRule(t, report, contract.RuleMapRemoved)
	if !report.Coverage.Unknown {
		t.Fatal("incomplete capture produced a conclusive check")
	}
	if len(report.Findings) == 0 {
		t.Fatal("incomplete capture produced no explanation")
	}
}

func TestZeroScopeNeverPasses(t *testing.T) {
	empty := snap("empty", snapshot.CoverageComplete, map[string]string{})
	report := contract.Check(empty, empty, contract.Policy{})
	if !report.Coverage.Unknown {
		t.Fatal("zero-scope check passed")
	}
	if report.Blocking(false) {
		t.Fatal("zero-scope check should be inconclusive, not blocking")
	}
}

func TestCheckIsDeterministic(t *testing.T) {
	base := one("base", doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read", Params: []map[string]any{param("q", true)}}))
	cand := one("cand", doc("m.com", "1.0.0", true,
		wireAction{Name: "b", Kind: "write"},
		wireAction{Name: "a", Kind: "write", Params: []map[string]any{param("q", false), param("r", true)}}))
	first := contract.Check(base, cand, contract.Policy{})
	second := contract.Check(base, cand, contract.Policy{})
	if len(first.Findings) != len(second.Findings) {
		t.Fatalf("finding count drifted: %d vs %d", len(first.Findings), len(second.Findings))
	}
	for i := range first.Findings {
		if first.Findings[i].ID != second.Findings[i].ID {
			t.Fatalf("finding %d id drifted: %s vs %s", i, first.Findings[i].ID, second.Findings[i].ID)
		}
	}
}

func TestAuditSingleSnapshot(t *testing.T) {
	body := doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read",
		Outcome: &wireOutcome{Status: "partial", MissingStep: "pay"}})
	body = strings.Replace(body, `"action_count":1`, `"action_count":2`, 1)
	s := snap("live", snapshot.CoverageComplete, map[string]string{"m.com": body})
	s.Manifest.Observations[0].SHA256 = strings.Repeat("0", 64)
	addObservation(&s, snapshot.KindSitesList, `{"total":1,"count":1,"next_cursor":null,"maps":[{"map_key":"m.com","version":"9.9.9","action_count":7,"requires_login":false,"partial":false,"actions":[{"name":"a"}]}]}`)
	addObservation(&s, snapshot.KindMCPTools, `{"tools":[{"name":"execute","annotations":{"readOnlyHint":true,"destructiveHint":true}},{"name":"execute","annotations":{}}]}`)
	addObservation(&s, snapshot.KindOpenAPI, `{"info":{"title":"AgentWeb Runtime API","version":"0.9.0"}}`)

	report := contract.Audit(s)
	wantRule(t, report, contract.RuleDeclaredActionCountMismatch, contract.Review)
	wantRule(t, report, contract.RuleMapPartialFlagMismatch, contract.Review)
	wantRule(t, report, contract.RuleCatalogDetailMismatch, contract.Review)
	wantRule(t, report, contract.RuleMCPDuplicateTool, contract.Review)
	wantRule(t, report, contract.RuleMCPAnnotationContradiction, contract.Review)
	wantRule(t, report, contract.RuleOpenAPIVersion, contract.Info)
}

// loadRealCapture imports the preserved public metadata through the same
// adapter a user would, so the audit under test sees real bytes.
func loadRealCapture(t *testing.T) (snapshot.Snapshot, error) {
	t.Helper()
	src, err := snapshot.NewLocalSource(filepath.Join("..", "..", "testdata", "captured", "index.json"))
	if err != nil {
		return snapshot.Snapshot{}, err
	}
	dir := filepath.Join(t.TempDir(), "real")
	if _, err := snapshot.Capture(context.Background(), src, snapshot.Plan{}, dir); err != nil {
		return snapshot.Snapshot{}, err
	}
	return snapshot.Load(dir)
}

func TestAuditRealEvidenceMakesNoDefectClaim(t *testing.T) {
	loaded, err := loadRealCapture(t)
	if err != nil {
		t.Fatalf("load real capture: %v", err)
	}
	report := contract.Audit(loaded)
	if report.Coverage.Unknown {
		t.Fatalf("real capture audited as inconclusive: %v", report.Coverage.Notes)
	}
	for _, finding := range report.Findings {
		if finding.Severity == contract.Breaking {
			t.Fatalf("audit of real preserved metadata claimed a break: %s %s", finding.RuleID, finding.Explanation)
		}
	}
}

// FuzzNormalizeDetail covers the critical parser: arbitrary bytes must never
// panic, and the same bytes must produce the same report.
func FuzzNormalizeDetail(f *testing.F) {
	f.Add([]byte(doc("m.com", "1.0.0", false, wireAction{Name: "a", Kind: "read"})))
	f.Add([]byte(`{}`))
	f.Add([]byte(`{"map_key":"m.com"}`))
	f.Add([]byte(`{"map_key":"m.com","actions":[{"name":"a","params":[{"name":"p","required":null}]}]}`))
	f.Add([]byte(`{"map_key":"m.com","version":null,"actions":null}`))
	f.Add([]byte("\xff\xfe\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<16 {
			t.Skip()
		}
		s := snap("base", snapshot.CoverageComplete, map[string]string{"m.com": string(data)})
		first := contract.Check(s, s, contract.Policy{})
		second := contract.Check(s, s, contract.Policy{})
		if len(first.Findings) != len(second.Findings) {
			t.Fatalf("finding count is not deterministic for %q", data)
		}
		for i := range first.Findings {
			if first.Findings[i].ID != second.Findings[i].ID {
				t.Fatalf("finding id is not deterministic for %q", data)
			}
		}
	})
}

func addObservation(s *snapshot.Snapshot, kind snapshot.Kind, payload string) {
	file := fmt.Sprintf("raw/extra-%d.json", len(s.Manifest.Observations))
	sum := sha256.Sum256([]byte(payload))
	s.Manifest.Observations = append(s.Manifest.Observations, snapshot.Observation{
		Kind: kind, Status: 200, File: file, SHA256: hex.EncodeToString(sum[:]),
		Bytes: int64(len(payload)), SourceURL: "https://example.test/" + string(kind),
	})
	if s.Raw == nil {
		s.Raw = map[string][]byte{}
	}
	s.Raw[file] = []byte(payload)
}
