package contract

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"mapguard/internal/snapshot"
)

// These tests exercise components *together*. Each individual rule has its own
// test; what follows is the failure that only appears when two of them meet.

func twoMapSnapshots(t *testing.T, baseBody, candBody, coverage string) (snapshot.Snapshot, snapshot.Snapshot) {
	t.Helper()
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	before := testSnapshot("cap-base", "complete", map[string]string{"m.com": baseBody},
		detailObs("m.com", baseBody, at))
	after := testSnapshot("cap-cand", coverage, map[string]string{"m.com": candBody},
		detailObs("m.com", candBody, at))
	return before, after
}

// TestUnknownEvidenceOutranksCompatibility is the precedence rule: a call that
// satisfies a new requirement must still be UNKNOWN when the contract it depends
// on could not be fully interpreted.
func TestUnknownEvidenceOutranksCompatibility(t *testing.T) {
	// The base publishes "dup" twice, so its meaning is not fully known.
	baseBody := impactDoc("m.com", specAction{name: "search", kind: "read",
		params: []specParam{{name: "q", required: yes()}, {name: "dup"}, {name: "dup"}}})
	candBody := impactDoc("m.com", specAction{name: "search", kind: "read",
		params: []specParam{{name: "q", required: yes()}, {name: "dup"}, {name: "dup"}, reqParam("region")}})

	before, after := twoMapSnapshots(t, baseBody, candBody, "complete")
	consumers := Consumers{Calls: []Call{
		// This call supplies the new requirement, so on metadata alone it is
		// compatible. The malformed base must override that.
		{Workflow: "w", MapKey: "m.com", Action: "search",
			Inputs: []Input{literal("q", "x"), literal("region", "eu")}},
	}}

	report := NewCache().Impact(before, after, Policy{}, consumers)
	if got := report.Counts.Unknown; got != 1 {
		t.Fatalf("unknown = %d, want 1: an uninterpretable contract must outrank compatibility\n%s",
			got, dumpImpact(report))
	}
	if got := report.Counts.Compatible; got != 0 {
		t.Fatalf("compatible = %d, want 0", got)
	}
	if !report.Unknown() {
		t.Fatal("report did not mark itself unknown")
	}
}

// TestIncompleteCaptureIsNeverAPass covers the capture rather than the contract:
// when the candidate did not observe everything, a call on a map that is merely
// absent must be UNKNOWN, never unaffected and never a removal.
func TestIncompleteCaptureIsNeverAPass(t *testing.T) {
	baseBody := impactDoc("m.com", specAction{name: "search", kind: "read"})
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	before := testSnapshot("cap-base", "complete", map[string]string{"m.com": baseBody},
		detailObs("m.com", baseBody, at))
	// The candidate is incomplete and simply never observed m.com.
	after := testSnapshot("cap-cand", "incomplete", map[string]string{})

	check := NewCache().Check(before, after, Policy{})
	if !check.Coverage.Unknown {
		t.Fatal("an incomplete capture produced a conclusive comparison")
	}
	if len(check.Coverage.Removed) != 0 {
		t.Fatalf("removed = %v, want none: absence in an incomplete capture is not a removal", check.Coverage.Removed)
	}

	consumers := Consumers{Calls: []Call{
		{Workflow: "w", MapKey: "m.com", Action: "search"},
	}}
	impact := NewCache().Impact(before, after, Policy{}, consumers)
	if impact.Counts.Unknown != 1 || impact.Counts.Unaffected != 0 {
		t.Fatalf("unknown=%d unaffected=%d, want 1/0\n%s",
			impact.Counts.Unknown, impact.Counts.Unaffected, dumpImpact(impact))
	}
	if !impact.Unknown() {
		t.Fatal("impact over an incomplete capture did not mark itself unknown")
	}
}

// TestMultipleFindingsAggregateToWorst checks that one call struck by several
// changes at once reports the most severe class and keeps every explanation.
func TestMultipleFindingsAggregateToWorst(t *testing.T) {
	baseBody := impactDoc("m.com", specAction{name: "search", kind: "read",
		params: []specParam{{name: "q", required: yes()}, {name: "legacy"}}})
	// The candidate removes "legacy", flips read to write, and adds a required
	// input the call does not send.
	candBody := impactDoc("m.com", specAction{name: "search", kind: "write",
		params: []specParam{{name: "q", required: yes()}, reqParam("region")}})

	before, after := twoMapSnapshots(t, baseBody, candBody, "complete")
	consumers := Consumers{Calls: []Call{
		{Workflow: "w", MapKey: "m.com", Action: "search",
			Inputs: []Input{literal("q", "x"), literal("legacy", "old")}},
	}}

	report := NewCache().Impact(before, after, Policy{}, consumers)
	if report.Counts.Incompatible != 1 {
		t.Fatalf("incompatible = %d, want 1\n%s", report.Counts.Incompatible, dumpImpact(report))
	}
	reasons := report.Impacts[0].Reasons
	if len(reasons) < 2 {
		t.Fatalf("kept %d reason(s), want every finding that reaches the call", len(reasons))
	}
	rules := map[string]bool{}
	for _, r := range reasons {
		rules[r.RuleID] = true
	}
	for _, want := range []string{RuleParamRequiredAdded, RuleParamRemoved, RuleActionKindReadToWrite} {
		if !rules[want] {
			t.Errorf("aggregated reasons omit %s", want)
		}
	}
}

// TestThreeInputStatesInOneReport pins the distinction the manifest exists for:
// the same new requirement must separate a call that omits it, one that sends
// null, and one that always sends a resolved value.
func TestThreeInputStatesInOneReport(t *testing.T) {
	baseBody := impactDoc("m.com", specAction{name: "search", kind: "read",
		params: []specParam{{name: "q", required: yes()}}})
	candBody := impactDoc("m.com", specAction{name: "search", kind: "read",
		params: []specParam{{name: "q", required: yes()}, reqParam("region")}})
	before, after := twoMapSnapshots(t, baseBody, candBody, "complete")

	consumers := Consumers{Calls: []Call{
		{Workflow: "omits", MapKey: "m.com", Action: "search", Inputs: []Input{literal("q", "x")}},
		{Workflow: "nulls", MapKey: "m.com", Action: "search", Inputs: []Input{literal("q", "x"), nullInput("region")}},
		{Workflow: "resolves", MapKey: "m.com", Action: "search", Inputs: []Input{literal("q", "x"), dynamic("region")}},
	}}
	report := NewCache().Impact(before, after, Policy{}, consumers)
	by := map[string]ImpactClass{}
	for _, im := range report.Impacts {
		by[im.Workflow] = im.Class
	}
	want := map[string]ImpactClass{
		"omits": ImpactIncompatible, "nulls": ImpactReview, "resolves": ImpactCompatible,
	}
	for workflow, class := range want {
		if by[workflow] != class {
			t.Errorf("%s = %q, want %q", workflow, by[workflow], class)
		}
	}
}

// TestCorruptIndexCannotTurnInvalidMetadataIntoAPass runs the two failure
// domains together: a damaged index and a contract MapGuard cannot interpret.
// The answer must match the unaided reference and must stay unknown.
func TestCorruptIndexCannotTurnInvalidMetadataIntoAPass(t *testing.T) {
	// A map whose detail is not a readable contract, in the candidate only.
	baseBody := impactDoc("m.com", specAction{name: "search", kind: "read"})
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	before := testSnapshot("cap-base", "complete", map[string]string{"m.com": baseBody},
		detailObs("m.com", baseBody, at))
	after := testSnapshot("cap-cand", "complete", map[string]string{"m.com": "{not json"},
		detailObs("m.com", "{not json", at))

	want := NewCache().Check(before, after, Policy{})

	dir := indexDir(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("contracts-%d-%s.idx", IndexFormatVersion, NormalizationVersion))
	if err := os.WriteFile(path, []byte("\x00garbage-not-an-index\xff"), 0o644); err != nil {
		t.Fatal(err)
	}
	cache, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := cache.Check(before, after, Policy{})
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("a corrupt index changed the report")
	}
	if !got.Coverage.Unknown {
		t.Fatal("malformed candidate metadata was reported as conclusive")
	}
}

// TestWrongIdentityIndexRecordIsDropped covers reuse under the wrong map key.
// A checksum proves the file is intact, not that a record is filed correctly.
func TestWrongIdentityIndexRecordIsDropped(t *testing.T) {
	dir := indexDir(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := indexBody{
		Format:        IndexFormatVersion,
		Normalization: NormalizationVersion,
		Records: []indexRecord{{
			Digest: "digest-of-a",
			MapKey: "a.com",
			// The map inside describes a different key: filing it under a.com
			// would hand a caller b.com's contract.
			Map: &Map{Key: "b.com", Evidence: Evidence{SHA256: "digest-of-a"}},
		}},
	}
	path := filepath.Join(dir, fmt.Sprintf("contracts-%d-%s.idx", IndexFormatVersion, NormalizationVersion))
	if err := os.WriteFile(path, encodeIndexForTest(t, body), 0o644); err != nil {
		t.Fatal(err)
	}
	ix, err := openIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ix.get("digest-of-a", "a.com"); ok {
		t.Fatal("a record whose map key disagrees with its slot was served")
	}
}

// TestStaleNormalizationVersionIsDropped keeps a rule change from reusing results
// produced by an older rule set, even when the file is otherwise well formed.
func TestStaleNormalizationVersionIsDropped(t *testing.T) {
	dir := indexDir(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := indexBody{
		Format:        IndexFormatVersion,
		Normalization: "0-an-older-rule-set",
		Records: []indexRecord{{
			Digest: "d", MapKey: "a.com",
			Map: &Map{Key: "a.com", Evidence: Evidence{SHA256: "d"}},
		}},
	}
	path := filepath.Join(dir, fmt.Sprintf("contracts-%d-%s.idx", IndexFormatVersion, NormalizationVersion))
	if err := os.WriteFile(path, encodeIndexForTest(t, body), 0o644); err != nil {
		t.Fatal(err)
	}
	ix, err := openIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ix.get("d", "a.com"); ok {
		t.Fatal("a record from a retired normalization version was served")
	}
}

// TestReusedMapCitesTheServingCapture checks the evidence a cached map carries.
// The same bytes seen in a second capture must be attributed to that capture and
// its fetch time, not to whichever run first parsed them.
func TestReusedMapCitesTheServingCapture(t *testing.T) {
	body := impactDoc("m.com", specAction{name: "search", kind: "read"})
	early := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	late := early.Add(48 * time.Hour)
	shared := testSnapshot("cap-one", "complete", map[string]string{"m.com": body},
		detailObs("m.com", body, early))
	later := testSnapshot("cap-two", "complete", map[string]string{"m.com": body},
		detailObs("m.com", body, late))

	cache := NewCache()
	_ = cache.Normalize(shared) // prime with the first capture
	got := cache.Normalize(later)

	m := got.Maps["m.com"]
	if m == nil {
		t.Fatal("map missing from the second normalization")
	}
	if m.Evidence.CaptureID != "cap-two" {
		t.Errorf("evidence cites capture %q, want cap-two", m.Evidence.CaptureID)
	}
	if !m.Evidence.FetchedAt.Equal(late) {
		t.Errorf("evidence cites fetch time %s, want the serving observation's %s",
			m.Evidence.FetchedAt, late)
	}
}

// TestIncompleteCoverageAloneForcesUnknown isolates the capture flag from every
// other anomaly. Both maps are present and identical, so the only reason this
// comparison is inconclusive is that the candidate did not observe everything it
// was asked for. Without this, treating an incomplete capture as complete goes
// unnoticed because a missing map usually supplies the unknown-ness instead.
func TestIncompleteCoverageAloneForcesUnknown(t *testing.T) {
	body := impactDoc("m.com", specAction{name: "search", kind: "read"})
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	before := testSnapshot("cap-base", "complete", map[string]string{"m.com": body},
		detailObs("m.com", body, at))
	after := testSnapshot("cap-cand", "incomplete", map[string]string{"m.com": body},
		detailObs("m.com", body, at))

	report := NewCache().Check(before, after, Policy{})
	if !report.Coverage.Unknown {
		t.Fatal("an incomplete candidate capture with no other anomaly was reported as conclusive")
	}
	var flagged bool
	for _, f := range report.Findings {
		if f.RuleID == RuleCoverageIncomplete {
			flagged = true
		}
	}
	if !flagged {
		t.Fatal("the incomplete capture produced no COVERAGE_INCOMPLETE finding")
	}
	if report.Blocking(false) {
		t.Fatal("an incomplete capture blocked as if it were a proven break")
	}
}

// dumpImpact renders the classes and reasons so a failure explains itself.
func dumpImpact(r ImpactReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "counts: incompatible=%d review=%d compatible=%d unaffected=%d unknown=%d\n",
		r.Counts.Incompatible, r.Counts.Review, r.Counts.Compatible, r.Counts.Unaffected, r.Counts.Unknown)
	for _, im := range r.Impacts {
		fmt.Fprintf(&b, "  %s %s/%s -> %s\n", im.Workflow, im.MapKey, im.Action, im.Class)
		for _, reason := range im.Reasons {
			fmt.Fprintf(&b, "      %s: %s\n", reason.RuleID, reason.Detail)
		}
	}
	return b.String()
}
