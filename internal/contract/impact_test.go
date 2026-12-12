package contract

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// impactDoc builds a map-detail payload with the actions and parameters a case
// needs, so a test states the contract it means instead of a JSON blob.
type specParam struct {
	name     string
	required *bool
}

type specAction struct {
	name   string
	kind   string
	params []specParam
}

func yes() *bool { v := true; return &v }
func no() *bool  { v := false; return &v }

func impactDoc(key string, actions ...specAction) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"map_key":%q,"host":%q,"version":"1.0.0","action_count":%d,`, key, key, len(actions))
	b.WriteString(`"requires_login":false,"connect_providers":[],"partial":false,"actions":[`)
	for i, a := range actions {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"name":%q,"kind":%q`, a.name, a.kind)
		if len(a.params) > 0 {
			b.WriteString(`,"params":[`)
			for j, p := range a.params {
				if j > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"name":%q`, p.name)
				if p.required != nil {
					fmt.Fprintf(&b, `,"required":%v`, *p.required)
				}
				b.WriteString("}")
			}
			b.WriteString("]")
		}
		b.WriteString("}")
	}
	b.WriteString("]}")
	return b.String()
}

func literal(name, value string) Input { return Input{Name: name, Kind: ValueLiteral, Value: value} }
func dynamic(name string) Input        { return Input{Name: name, Kind: ValueDynamic} }
func nullInput(name string) Input      { return Input{Name: name, Kind: ValueNull} }

// TestImpactBriefExample is the case from the brief: an action accepts query,
// a new version requires region, and different workflows supply different
// things. Each must land in its own class.
func TestImpactBriefExample(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	baseBody := impactDoc("asos.com", specAction{name: "search_products", kind: "read",
		params: []specParam{{name: "query", required: yes()}}})
	candBody := impactDoc("asos.com", specAction{name: "search_products", kind: "read",
		params: []specParam{{name: "query", required: yes()}, {name: "region", required: yes()}}})

	before := testSnapshot("cap-base", "complete", map[string]string{"asos.com": baseBody},
		detailObs("asos.com", baseBody, at))
	after := testSnapshot("cap-cand", "complete", map[string]string{"asos.com": candBody},
		detailObs("asos.com", candBody, at))

	consumers := Consumers{Calls: []Call{
		{Workflow: "workflow-a", MapKey: "asos.com", Action: "search_products",
			Inputs: []Input{literal("query", "shoes")}},
		{Workflow: "workflow-b", MapKey: "asos.com", Action: "search_products",
			Inputs: []Input{literal("query", "shoes"), literal("region", "eu")}},
		{Workflow: "workflow-c", MapKey: "asos.com", Action: "browse",
			Inputs: []Input{literal("query", "shoes")}},
		{Workflow: "workflow-d", MapKey: "asos.com", Action: "search_products",
			Inputs: []Input{literal("query", "shoes"), nullInput("region")}},
		{Workflow: "workflow-e", MapKey: "asos.com", Action: "search_products",
			Inputs: []Input{literal("query", "shoes"), dynamic("region")}},
	}}

	report := NewCache().Impact(before, after, Policy{}, consumers)
	if got := report.Counts.Incompatible; got != 1 {
		t.Fatalf("incompatible = %d, want 1", got)
	}
	if got := report.Counts.Compatible; got != 2 {
		t.Fatalf("compatible = %d, want 2 (literal region and dynamic region)", got)
	}
	if got := report.Counts.Review; got != 1 {
		t.Fatalf("needs_review = %d, want 1 (null region)", got)
	}
	if got := report.Counts.Unknown; got != 1 {
		t.Fatalf("unknown = %d, want 1 (action never in the base capture)", got)
	}
	if got := report.Counts.Unaffected; got != 0 {
		t.Fatalf("unaffected = %d, want 0", got)
	}

	byWorkflow := map[string]CallImpact{}
	for _, im := range report.Impacts {
		byWorkflow[im.Workflow] = im
	}
	if got := byWorkflow["workflow-a"].Class; got != ImpactIncompatible {
		t.Errorf("workflow-a class = %q, want incompatible", got)
	}
	if got := byWorkflow["workflow-a"].Reasons[0].Witness; !strings.Contains(got, "omits region") {
		t.Errorf("workflow-a witness = %q, want it to name the omitted input", got)
	}
	if got := byWorkflow["workflow-b"].Class; got != ImpactCompatible {
		t.Errorf("workflow-b class = %q, want compatible", got)
	}
	// The finding's witness illustrates a call that omits the new requirement.
	// It must not be attached to a call that supplies it, which would contradict
	// that call's own verdict.
	for _, r := range byWorkflow["workflow-b"].Reasons {
		if r.Witness != "" {
			t.Errorf("a compatible call carried the omission witness %q", r.Witness)
		}
	}
	if got := byWorkflow["workflow-e"].Class; got != ImpactCompatible {
		t.Errorf("workflow-e class = %q, want compatible", got)
	}
	if got := byWorkflow["workflow-d"].Class; got != ImpactReview {
		t.Errorf("workflow-d class = %q, want needs_review", got)
	}

	// Satisfying the metadata is not a claim of runtime safety.
	var warned bool
	for _, n := range report.Notes {
		if strings.Contains(n, "not a guarantee") {
			warned = true
		}
	}
	if !warned {
		t.Error("a compatible call was reported without the runtime caveat")
	}
}

// TestImpactJudgeTable fixes the meaning of every rule for one call.
func TestImpactJudgeTable(t *testing.T) {
	withQ := Call{MapKey: "m", Action: "a", Inputs: []Input{literal("q", "x"), literal("r", "y")}}
	onlyQ := Call{MapKey: "m", Action: "a", Inputs: []Input{literal("q", "x")}}
	noInputs := Call{MapKey: "m", Action: "a"}
	nullR := Call{MapKey: "m", Action: "a", Inputs: []Input{nullInput("r")}}
	dynR := Call{MapKey: "m", Action: "a", Inputs: []Input{dynamic("r")}}

	cases := []struct {
		name  string
		rule  string
		param string
		call  Call
		want  ImpactClass // "" means the finding does not reach the call
	}{
		{"required added, omitted", RuleParamRequiredAdded, "r", onlyQ, ImpactIncompatible},
		{"required added, supplied", RuleParamRequiredAdded, "r", withQ, ImpactCompatible},
		{"required added, null", RuleParamRequiredAdded, "r", nullR, ImpactReview},
		{"required added, dynamic", RuleParamRequiredAdded, "r", dynR, ImpactCompatible},
		{"optional became required, omitted", RuleParamOptionalToRequired, "r", onlyQ, ImpactIncompatible},
		{"required flag unknown, omitted", RuleParamRequiredUnknown, "r", onlyQ, ImpactUnknown},
		{"required flag unknown, supplied", RuleParamRequiredUnknown, "r", withQ, ImpactCompatible},
		{"param removed, still sent", RuleParamRemoved, "r", withQ, ImpactReview},
		{"param removed, not sent", RuleParamRemoved, "r", onlyQ, ""},
		{"required became optional", RuleParamRequiredToOptional, "r", onlyQ, ImpactCompatible},
		{"default changed, omitted", RuleParamDefaultChanged, "r", onlyQ, ImpactReview},
		{"default changed, supplied", RuleParamDefaultChanged, "r", withQ, ""},
		{"default added, omitted", RuleParamDefaultAdded, "r", onlyQ, ImpactReview},
		{"default removed, omitted", RuleParamDefaultRemoved, "r", noInputs, ImpactReview},
		{"action removed", RuleActionRemoved, "", withQ, ImpactIncompatible},
		{"map removed", RuleMapRemoved, "", withQ, ImpactIncompatible},
		{"absence unconfirmed", RuleMapAbsenceUnconfirmed, "", withQ, ImpactUnknown},
		{"coverage missing", RuleCoverageMissing, "", withQ, ImpactUnknown},
		{"read to write", RuleActionKindReadToWrite, "", withQ, ImpactReview},
		{"write to read", RuleActionKindWriteToRead, "", withQ, ImpactReview},
		{"kind unsupported", RuleActionKindUnsupported, "", withQ, ImpactUnknown},
		{"auth added or changed", RuleActionAuthAddedOrChanged, "", withQ, ImpactReview},
		{"auth removed", RuleActionAuthRemoved, "", withQ, ImpactReview},
		{"map login changed", RuleMapLoginChanged, "", withQ, ImpactReview},
		{"map providers changed", RuleMapProvidersChanged, "", withQ, ImpactReview},
		{"map partial changed", RuleMapPartialChanged, "", withQ, ImpactReview},
		{"outcome worsened", RuleOutcomeWorsened, "", withQ, ImpactReview},
		{"outcome step changed", RuleOutcomeMissingStepChange, "", withQ, ImpactReview},
		{"outcome unsupported", RuleOutcomeUnsupported, "", withQ, ImpactUnknown},
		{"version changed", RuleMapVersionChanged, "", withQ, ""},
		{"version unchanged", RuleMapVersionUnchanged, "", withQ, ""},
		{"description changed", RuleDescriptionChanged, "", withQ, ""},
		{"action added", RuleActionAdded, "", withQ, ""},
		{"map added", RuleMapAdded, "", withQ, ""},
		{"outcome improved", RuleOutcomeImproved, "", withQ, ""},
		{"unknown rule", "SOME_FUTURE_RULE", "", withQ, ImpactUnknown},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := Finding{RuleID: tc.rule, MapKey: "m", Action: "a", Param: tc.param, Severity: Breaking}
			if tc.rule == RuleMapRemoved || tc.rule == RuleMapLoginChanged {
				f.Action = ""
			}
			got := judge(f, tc.call)
			if tc.want == "" {
				if got.present {
					t.Fatalf("finding reached the call as %q, want it not to apply", got.class)
				}
				return
			}
			if !got.present {
				t.Fatalf("finding did not reach the call, want %q", tc.want)
			}
			if got.class != tc.want {
				t.Fatalf("class = %q, want %q", got.class, tc.want)
			}
			if got.reason.Detail == "" {
				t.Fatal("a judgement carried no explanation")
			}
		})
	}
}

// naiveImpact is the reference: every call tested against every finding. It is
// exactly the O(calls x findings) shape the reverse index replaces, kept here so
// the fast path can be proved equivalent.
func naiveImpact(bc Contract, report Report, consumers Consumers) []string {
	ordinal := make(map[string]int, len(consumers.Calls))
	var out []string
	for _, call := range consumers.Calls {
		n := ordinal[call.Workflow]
		ordinal[call.Workflow] = n + 1
		class := ImpactUnaffected
		if _, ok := unknownTarget(bc, call); ok {
			class = ImpactUnknown
		}
		for _, f := range report.Findings {
			if f.MapKey != call.MapKey {
				continue
			}
			if f.Action != "" && f.Action != call.Action {
				continue
			}
			j := judge(f, call)
			if !j.present {
				continue
			}
			if j.class.rank() > class.rank() {
				class = j.class
			}
		}
		if class == ImpactUnaffected {
			continue
		}
		out = append(out, fmt.Sprintf("%s|%d|%s|%s|%s", call.Workflow, n, call.MapKey, call.Action, class))
	}
	sort.Strings(out)
	return out
}

func impactKeys(r ImpactReport) []string {
	out := make([]string, 0, len(r.Impacts))
	for _, im := range r.Impacts {
		out = append(out, fmt.Sprintf("%s|%d|%s|%s|%s", im.Workflow, im.Ordinal, im.MapKey, im.Action, im.Class))
	}
	sort.Strings(out)
	return out
}

// TestImpactMatchesNaiveReference proves the reverse index selects exactly the
// calls a full double loop would, across a mixed catalogue.
func TestImpactMatchesNaiveReference(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	baseBodies := map[string]string{
		"a.com": impactDoc("a.com", specAction{name: "search", kind: "read",
			params: []specParam{{name: "q", required: yes()}, {name: "lang"}}}),
		"b.com": impactDoc("b.com", specAction{name: "search", kind: "read",
			params: []specParam{{name: "q", required: yes()}}},
			specAction{name: "buy", kind: "read"}),
		"c.com": impactDoc("c.com", specAction{name: "search", kind: "read",
			params: []specParam{{name: "q", required: yes()}}}),
	}
	afterBodies := map[string]string{
		// adds a required param and changes nothing else
		"a.com": impactDoc("a.com", specAction{name: "search", kind: "read",
			params: []specParam{{name: "q", required: yes()}, {name: "lang"}, reqParam("region")}}),
		// removes buy and turns search into a write
		"b.com": impactDoc("b.com", specAction{name: "search", kind: "write",
			params: []specParam{{name: "q", required: yes()}}}),
		// unchanged
		"c.com": impactDoc("c.com", specAction{name: "search", kind: "read",
			params: []specParam{{name: "q", required: yes()}}}),
	}

	base := testSnapshot("cap-base", "complete", baseBodies,
		detailObs("a.com", baseBodies["a.com"], at),
		detailObs("b.com", baseBodies["b.com"], at),
		detailObs("c.com", baseBodies["c.com"], at))
	cand := testSnapshot("cap-cand", "complete", afterBodies,
		detailObs("a.com", afterBodies["a.com"], at),
		detailObs("b.com", afterBodies["b.com"], at),
		detailObs("c.com", afterBodies["c.com"], at))

	consumers := Consumers{Calls: []Call{
		{Workflow: "w1", MapKey: "a.com", Action: "search", Inputs: []Input{literal("q", "x")}},
		{Workflow: "w1", MapKey: "a.com", Action: "search", Inputs: []Input{literal("q", "x"), literal("region", "eu")}},
		{Workflow: "w1", MapKey: "b.com", Action: "buy"},
		{Workflow: "w2", MapKey: "b.com", Action: "search", Inputs: []Input{literal("q", "x")}},
		{Workflow: "w2", MapKey: "c.com", Action: "search", Inputs: []Input{literal("q", "x")}},
		{Workflow: "w3", MapKey: "c.com", Action: "nope"},
		{Workflow: "w3", MapKey: "ghost.com", Action: "search"},
		{Workflow: "w4", MapKey: "b.com", Action: "buy", Inputs: []Input{nullInput("z")}},
	}}

	cache := NewCache()
	bc := cache.Normalize(base)
	ac := cache.Normalize(cand)
	report := buildReport(base, cand, bc, ac, Policy{}, true)
	got := analyseImpact(bc, report, consumers)

	want := naiveImpact(bc, report, consumers)
	if have := impactKeys(got); !reflect.DeepEqual(have, want) {
		t.Fatalf("reverse index disagrees with the naive reference\n got: %v\nwant: %v", have, want)
	}

	// The counts must add up to every call, with nothing silently uncounted.
	total := got.Counts.Incompatible + got.Counts.Review + got.Counts.Compatible +
		got.Counts.Unaffected + got.Counts.Unknown
	if total != len(consumers.Calls) {
		t.Fatalf("counts sum to %d, want %d", total, len(consumers.Calls))
	}
}

// reqParam adds a parameter that the candidate declares required.
func reqParam(name string) specParam { return specParam{name: name, required: yes()} }

func TestImpactEmptyManifestIsNotAPass(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	body := impactDoc("a.com", specAction{name: "search", kind: "read"})
	before := testSnapshot("cap-base", "complete", map[string]string{"a.com": body}, detailObs("a.com", body, at))
	after := testSnapshot("cap-cand", "complete", map[string]string{"a.com": body}, detailObs("a.com", body, at))

	report := NewCache().Impact(before, after, Policy{}, Consumers{})
	if report.Calls != 0 {
		t.Fatalf("calls = %d, want 0", report.Calls)
	}
	if !report.Unknown() {
		t.Fatal("an empty consumer manifest reported a conclusive result")
	}
	var noted bool
	for _, n := range report.Notes {
		if strings.Contains(n, "no calls") {
			noted = true
		}
	}
	if !noted {
		t.Fatal("an empty consumer manifest produced no explanation")
	}
}

func TestImpactDeterministic(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	base := impactDoc("a.com", specAction{name: "search", kind: "read",
		params: []specParam{{name: "q", required: yes()}}})
	cand := impactDoc("a.com", specAction{name: "search", kind: "write",
		params: []specParam{{name: "q", required: yes()}, reqParam("region")}})
	before := testSnapshot("cap-base", "complete", map[string]string{"a.com": base}, detailObs("a.com", base, at))
	after := testSnapshot("cap-cand", "complete", map[string]string{"a.com": cand}, detailObs("a.com", cand, at))

	var consumers Consumers
	for i := 0; i < 50; i++ {
		workflow := fmt.Sprintf("w%02d", i%7)
		if i%3 == 0 {
			consumers.Calls = append(consumers.Calls, Call{Workflow: workflow, MapKey: "a.com", Action: "search"})
		} else {
			consumers.Calls = append(consumers.Calls, Call{Workflow: workflow, MapKey: "a.com", Action: "search",
				Inputs: []Input{literal("region", "eu")}})
		}
	}
	first := NewCache().Impact(before, after, Policy{}, consumers)
	for i := 0; i < 5; i++ {
		again := NewCache().Impact(before, after, Policy{}, consumers)
		if !reflect.DeepEqual(first, again) {
			t.Fatal("impact output is not deterministic")
		}
	}
}

func TestImpactConcurrent(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	base := impactDoc("a.com", specAction{name: "search", kind: "read",
		params: []specParam{{name: "q", required: yes()}}})
	cand := impactDoc("a.com", specAction{name: "search", kind: "read",
		params: []specParam{{name: "q", required: yes()}, reqParam("region")}})
	before := testSnapshot("cap-base", "complete", map[string]string{"a.com": base}, detailObs("a.com", base, at))
	after := testSnapshot("cap-cand", "complete", map[string]string{"a.com": cand}, detailObs("a.com", cand, at))

	consumers := Consumers{Calls: []Call{
		{Workflow: "w", MapKey: "a.com", Action: "search", Inputs: []Input{literal("q", "x")}},
		{Workflow: "w", MapKey: "a.com", Action: "search", Inputs: []Input{literal("q", "x"), literal("region", "eu")}},
	}}
	want := NewCache().Impact(before, after, Policy{}, consumers)

	shared := NewCache()
	var wg sync.WaitGroup
	results := make([]ImpactReport, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = shared.Impact(before, after, Policy{}, consumers)
		}(i)
	}
	wg.Wait()
	for i, got := range results {
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("concurrent run %d differs from the serial result", i)
		}
	}
}

func TestDecodeConsumersRejectsBadManifests(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want string
	}{
		{"unknown field", `{"workflows":[{"id":"w","calls":[{"map":"a","action":"b","input":[]}]}]}`, "unknown field"},
		{"no workflow id", `{"workflows":[{"calls":[]}]}`, "no id"},
		{"duplicate workflow", `{"workflows":[{"id":"w"},{"id":"w"}]}`, "declared twice"},
		{"no map", `{"workflows":[{"id":"w","calls":[{"action":"b"}]}]}`, "no map"},
		{"no action", `{"workflows":[{"id":"w","calls":[{"map":"a"}]}]}`, "no action"},
		{"bad kind", `{"workflows":[{"id":"w","calls":[{"map":"a","action":"b","inputs":[{"name":"q","kind":"maybe"}]}]}]}`, "want literal"},
		{"duplicate input", `{"workflows":[{"id":"w","calls":[{"map":"a","action":"b","inputs":[{"name":"q","kind":"null"},{"name":"q","kind":"null"}]}]}]}`, "supplied twice"},
		{"value on null", `{"workflows":[{"id":"w","calls":[{"map":"a","action":"b","inputs":[{"name":"q","kind":"null","value":"x"}]}]}]}`, "cannot also carry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeConsumers(strings.NewReader(tc.doc))
			if err == nil {
				t.Fatal("manifest was accepted, want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestDecodeConsumersAcceptsTheFourInputStates(t *testing.T) {
	doc := `{"workflows":[{"id":"w","calls":[
		{"map":"a.com","action":"search","inputs":[
			{"name":"absent_is_omitted","kind":"literal","value":"x"},
			{"name":"nulled","kind":"null"},
			{"name":"computed","kind":"dynamic"}]}]}]}`
	got, err := DecodeConsumers(strings.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(got.Calls))
	}
	inputs := got.Calls[0].Inputs
	if len(inputs) != 3 {
		t.Fatalf("inputs = %d, want 3", len(inputs))
	}
	if inputs[0].Kind != ValueLiteral || inputs[0].Value != "x" {
		t.Fatalf("literal input round-tripped as %+v", inputs[0])
	}
	if _, ok := input(got.Calls[0], "never_supplied"); ok {
		t.Fatal("an omitted input was reported as supplied")
	}
	if in, ok := input(got.Calls[0], "nulled"); !ok || in.Kind != ValueNull {
		t.Fatal("a null input was not preserved as null")
	}
}
