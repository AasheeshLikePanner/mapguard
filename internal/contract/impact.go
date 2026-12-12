package contract

import (
	"fmt"
	"sort"

	"mapguard/internal/snapshot"
)

// ImpactClass is how one consumer call stands against the changes found.
//
// The classes are ordered by how much attention they demand. Compatible means
// the call satisfies the published metadata for the changes that were checked.
// It never means the workflow is safe at runtime: a value resolved at call time,
// a merchant-side behaviour change, or a change the capture did not observe can
// all still break it.
type ImpactClass string

const (
	ImpactIncompatible ImpactClass = "incompatible"
	ImpactUnknown      ImpactClass = "unknown"
	ImpactReview       ImpactClass = "needs_review"
	ImpactCompatible   ImpactClass = "compatible"
	ImpactUnaffected   ImpactClass = "unaffected"
)

func (c ImpactClass) rank() int {
	switch c {
	case ImpactIncompatible:
		return 4
	case ImpactUnknown:
		return 3
	case ImpactReview:
		return 2
	case ImpactCompatible:
		return 1
	default:
		return 0
	}
}

// ImpactReason is one finding's effect on one call.
type ImpactReason struct {
	RuleID   string   `json:"rule_id"`
	Severity Severity `json:"severity"`
	Param    string   `json:"param,omitempty"`
	Detail   string   `json:"detail"`
	Witness  string   `json:"witness,omitempty"`
}

// CallImpact is the verdict for one consumer call that a change touches.
type CallImpact struct {
	Workflow string         `json:"workflow"`
	Ordinal  int            `json:"ordinal"`
	MapKey   string         `json:"map_key"`
	Action   string         `json:"action"`
	Class    ImpactClass    `json:"class"`
	Reasons  []ImpactReason `json:"reasons"`
}

// ImpactCounts is the per-class total over every call in the manifest.
type ImpactCounts struct {
	Incompatible int `json:"incompatible"`
	Review       int `json:"needs_review"`
	Compatible   int `json:"compatible"`
	Unaffected   int `json:"unaffected"`
	Unknown      int `json:"unknown"`
}

// ImpactReport is the impact of one comparison on the known consumer calls.
type ImpactReport struct {
	EngineVersion    string         `json:"engine_version"`
	Command          string         `json:"command"`
	Base             string         `json:"base"`
	Candidate        string         `json:"candidate"`
	BaseCapture      string         `json:"base_capture"`
	CandidateCapture string         `json:"candidate_capture"`
	Workflows        int            `json:"workflows"`
	Calls            int            `json:"calls"`
	Counts           ImpactCounts   `json:"counts"`
	Impacts          []CallImpact   `json:"impacts"`
	Notes            []string       `json:"notes,omitempty"`
	Coverage         ReportCoverage `json:"coverage"`
}

// Blocking reports whether an impact report fails a gate. Incompatible calls
// always block. Under strict, calls needing review block as well.
func (r ImpactReport) Blocking(strict bool) bool {
	if r.Counts.Incompatible > 0 {
		return true
	}
	return strict && r.Counts.Review > 0
}

// Unknown reports whether the report rests on incomplete evidence. An empty
// manifest proves nothing about any workflow, so it is not a pass either.
func (r ImpactReport) Unknown() bool {
	return r.Calls == 0 || r.Counts.Unknown > 0 || r.Coverage.Unknown
}

// Impact compares two snapshots and reports which known consumer calls the
// changes affect. It runs the ordinary comparison and projects its findings
// onto the manifest, so there is exactly one implementation of what counts as a
// compatibility change.
func (c *Cache) Impact(before, after snapshot.Snapshot, policy Policy, consumers Consumers) ImpactReport {
	c.index.enable(sharesPayloads(before, after))
	bc := c.Normalize(before)
	ac := c.Normalize(after)
	return analyseImpact(bc, buildReport(before, after, bc, ac, policy, true), consumers)
}

// actionKey addresses one action inside one map. Map and action identity is
// exact: a host is not a map key and an action name is not a prefix.
type actionKey struct {
	MapKey string
	Action string
}

// callIndex is the reverse dependency index: from a changed identity to the
// calls that depend on it. Building it costs one pass over the manifest; using
// it makes finding work proportional to affected calls rather than to calls
// times findings.
type callIndex struct {
	byAction map[actionKey][]int32
	byMap    map[string][]int32
}

// buildCallIndex indexes the calls by map and by action in a single pass. It
// also counts workflows and reports, by call position, the calls whose target
// the base contract never observed.
//
// The maps are sized from a sample rather than from len(calls): a manifest of a
// million calls still has only as many distinct identities as the catalogue has
// actions, and pre-sizing to the call count would allocate a bucket array for
// every call.
func buildCallIndex(calls []Call, bc Contract) (callIndex, map[string]int, map[int32]ImpactReason) {
	const sample = 4096
	estimate := len(calls)
	if estimate > sample {
		estimate = sample
	}
	idx := callIndex{
		byAction: make(map[actionKey][]int32, estimate),
		byMap:    make(map[string][]int32, estimate),
	}
	workflows := make(map[string]int, estimate)

	var missing map[int32]ImpactReason
	for i, c := range calls {
		n := int32(i)
		key := actionKey{c.MapKey, c.Action}
		idx.byAction[key] = append(idx.byAction[key], n)
		idx.byMap[c.MapKey] = append(idx.byMap[c.MapKey], n)
		workflows[c.Workflow] = workflows[c.Workflow] + 1
		if why, ok := unknownTarget(bc, c); ok {
			if missing == nil {
				missing = map[int32]ImpactReason{}
			}
			missing[n] = why
		}
	}
	return idx, workflows, missing
}

// unknownTarget reports whether the base capture never observed what this call
// invokes. A call the base cannot vouch for cannot be judged against changes to
// that contract.
func unknownTarget(bc Contract, c Call) (ImpactReason, bool) {
	m, ok := bc.Maps[c.MapKey]
	if !ok {
		return ImpactReason{
			RuleID: "CONSUMER_TARGET_UNOBSERVED",
			Detail: fmt.Sprintf("the base capture has no map %q, so this call cannot be checked against it", c.MapKey),
		}, true
	}
	if _, ok := m.Actions[c.Action]; !ok {
		return ImpactReason{
			RuleID: "CONSUMER_TARGET_UNOBSERVED",
			Detail: fmt.Sprintf("the base capture of %q advertises no action %q, so this call cannot be checked against it", c.MapKey, c.Action),
		}, true
	}
	return ImpactReason{}, false
}

// visit runs fn for every call a finding can affect. An action-scoped finding
// reaches only that action's calls; a map-scoped finding reaches every call on
// the map.
func (idx callIndex) visit(f Finding, fn func(int32)) {
	if f.Action != "" {
		for _, i := range idx.byAction[actionKey{f.MapKey, f.Action}] {
			fn(i)
		}
		return
	}
	for _, i := range idx.byMap[f.MapKey] {
		fn(i)
	}
}

// analyseImpact projects the report's findings onto the consumer manifest.
func analyseImpact(bc Contract, report Report, consumers Consumers) ImpactReport {
	out := ImpactReport{
		EngineVersion:    report.EngineVersion,
		Command:          "impact",
		Base:             report.Base,
		Candidate:        report.Candidate,
		BaseCapture:      report.BaseCapture,
		CandidateCapture: report.CandidateCapture,
		Calls:            len(consumers.Calls),
		Coverage:         report.Coverage,
	}
	out.Workflows = countWorkflows(consumers.Calls)

	idx, workflows, missing := buildCallIndex(consumers.Calls, bc)
	out.Workflows = len(workflows)
	classes := make([]ImpactClass, len(consumers.Calls))
	for i := range classes {
		classes[i] = ImpactUnaffected
	}
	var reasons map[int32][]ImpactReason
	record := func(i int32, r ImpactReason) {
		if reasons == nil {
			reasons = make(map[int32][]ImpactReason, len(report.Findings))
		}
		reasons[i] = append(reasons[i], r)
	}

	for i, why := range missing {
		classes[i] = ImpactUnknown
		record(i, why)
	}

	for _, f := range report.Findings {
		idx.visit(f, func(i int32) {
			j := judge(f, consumers.Calls[i])
			if !j.present {
				return
			}
			if j.class.rank() > classes[i].rank() {
				classes[i] = j.class
			}
			if j.class != ImpactUnaffected {
				record(i, j.reason)
			}
		})
	}

	// One ascending pass assigns workflow ordinals, counts the classes and emits
	// the calls that need attention, so the cost stays linear in the amount of
	// output rather than doing a second scan.
	ordinal := make(map[string]int, len(workflows))
	for i, class := range classes {
		switch class {
		case ImpactIncompatible:
			out.Counts.Incompatible++
		case ImpactUnknown:
			out.Counts.Unknown++
		case ImpactReview:
			out.Counts.Review++
		case ImpactCompatible:
			out.Counts.Compatible++
		default:
			out.Counts.Unaffected++
		}
		call := consumers.Calls[i]
		n := ordinal[call.Workflow]
		ordinal[call.Workflow] = n + 1
		if class == ImpactUnaffected {
			continue
		}
		out.Impacts = append(out.Impacts, CallImpact{
			Workflow: call.Workflow,
			Ordinal:  n,
			MapKey:   call.MapKey,
			Action:   call.Action,
			Class:    class,
			Reasons:  reasons[int32(i)],
		})
	}

	sort.SliceStable(out.Impacts, func(i, j int) bool {
		a, b := out.Impacts[i], out.Impacts[j]
		if a.Class != b.Class {
			return a.Class.rank() > b.Class.rank()
		}
		if a.Workflow != b.Workflow {
			return a.Workflow < b.Workflow
		}
		if a.Ordinal != b.Ordinal {
			return a.Ordinal < b.Ordinal
		}
		return a.Action < b.Action
	})

	out.Notes = impactNotes(report, out)
	return out
}

func countWorkflows(calls []Call) int {
	seen := make(map[string]struct{}, len(calls)/4+1)
	for _, c := range calls {
		seen[c.Workflow] = struct{}{}
	}
	return len(seen)
}

// judgement is one finding read against one call.
type judgement struct {
	present bool
	class   ImpactClass
	reason  ImpactReason
}

func verdict(class ImpactClass, f Finding, detail string) judgement {
	// The finding's witness is a symbolic call that omits the new requirement,
	// so it illustrates a break. Attaching it to a call that does supply the
	// input would contradict that call's own verdict.
	witness := ""
	if class == ImpactIncompatible {
		witness = f.Witness
	}
	return judgement{
		present: true,
		class:   class,
		reason: ImpactReason{
			RuleID:   f.RuleID,
			Severity: f.Severity,
			Param:    f.Param,
			Detail:   detail,
			Witness:  witness,
		},
	}
}

// notAffected is the zero judgement: the finding does not reach this call.
var notAffected = judgement{}

// judge reads one finding against one call. It never re-derives the change
// rules: it interprets the finding the engine already produced, and decides
// only whether this particular call is caught by it.
func judge(f Finding, call Call) judgement {
	switch f.RuleID {
	case RuleParamRequiredAdded, RuleParamOptionalToRequired:
		in, supplied := input(call, f.Param)
		if !supplied {
			return verdict(ImpactIncompatible, f,
				fmt.Sprintf("the call does not supply %s, which the new contract requires", f.Param))
		}
		switch in.Kind {
		case ValueNull:
			return verdict(ImpactReview, f,
				fmt.Sprintf("the call passes %s as null; whether the provider accepts null for a required input is not published", f.Param))
		case ValueDynamic:
			return verdict(ImpactCompatible, f,
				fmt.Sprintf("the call supplies %s, resolved at call time; presence is satisfied and the value is not verifiable here", f.Param))
		}
		return verdict(ImpactCompatible, f,
			fmt.Sprintf("the call already supplies %s", f.Param))

	case RuleParamRequiredUnknown:
		if _, supplied := input(call, f.Param); supplied {
			return verdict(ImpactCompatible, f,
				fmt.Sprintf("the call supplies %s, so the unpublished required flag does not affect it", f.Param))
		}
		return verdict(ImpactUnknown, f,
			fmt.Sprintf("the call omits %s, whose required flag the base metadata does not publish", f.Param))

	case RuleParamRemoved:
		if _, supplied := input(call, f.Param); supplied {
			return verdict(ImpactReview, f,
				fmt.Sprintf("the call still sends %s, which the new contract no longer declares", f.Param))
		}
		return notAffected

	case RuleParamRequiredToOptional:
		return verdict(ImpactCompatible, f,
			fmt.Sprintf("%s became optional; the call may keep sending it", f.Param))

	case RuleParamDefaultAdded, RuleParamDefaultRemoved, RuleParamDefaultChanged:
		// A default only applies to a call that omits the input.
		if _, supplied := input(call, f.Param); supplied {
			return notAffected
		}
		return verdict(ImpactReview, f,
			fmt.Sprintf("the call omits %s, so the changed default applies to it", f.Param))

	case RuleActionRemoved:
		return verdict(ImpactIncompatible, f,
			"the action this call invokes is no longer advertised")

	case RuleMapRemoved:
		return verdict(ImpactIncompatible, f,
			"the map key this call uses is confirmed absent")

	case RuleMapAbsenceUnconfirmed, RuleCoverageMissing:
		return verdict(ImpactUnknown, f,
			"the map is missing without confirmed absence, so this call cannot be judged")

	case RuleActionKindReadToWrite:
		return verdict(ImpactReview, f,
			"the action this call invokes is now declared write; whether that is acceptable depends on what the workflow does with it")

	case RuleActionKindWriteToRead:
		return verdict(ImpactReview, f,
			"the action is now declared read; that is not a grant that the call is free of side effects")

	case RuleActionKindUnsupported, RuleOutcomeUnsupported:
		return verdict(ImpactUnknown, f,
			"a published field is outside what MapGuard interprets, so this call's status is undecided")

	case RuleActionAuthAddedOrChanged:
		return verdict(ImpactReview, f,
			"the account provider changed; an existing binding may not satisfy it")

	case RuleActionAuthRemoved:
		return verdict(ImpactReview, f,
			"the action no longer declares an account provider; the authority change may matter to this workflow")

	case RuleMapLoginChanged, RuleMapProvidersChanged, RuleMapPartialChanged:
		return verdict(ImpactReview, f,
			"a map-level flag changed, and this call is on that map")

	case RuleOutcomeWorsened:
		return verdict(ImpactReview, f,
			"the action advertises a worse ability to finish its job")

	case RuleOutcomeMissingStepChange:
		return verdict(ImpactReview, f,
			"the action still stops short of its job but names a different missing step")

	// Rules that describe the version, the description, additions or improved
	// capabilities do not change what an existing call can send.
	case RuleMapVersionChanged, RuleMapVersionUnchanged, RuleDescriptionChanged,
		RuleMapUnknownField, RuleMapAdded, RuleActionAdded, RuleOutcomeImproved:
		return notAffected
	}

	// A rule this build does not know about could mean anything. It must not
	// disappear into a pass.
	return verdict(ImpactUnknown, f,
		"this build does not interpret "+f.RuleID+", so its effect on this call is undecided")
}

func impactNotes(report Report, out ImpactReport) []string {
	var notes []string
	if report.Coverage.Unknown {
		notes = append(notes, "the comparison itself is inconclusive; calls marked unaffected may be affected by changes the capture did not observe")
	}
	notes = append(notes, report.Coverage.Notes...)
	if out.Counts.Compatible > 0 {
		notes = append(notes,
			"compatible describes the published metadata for the changes checked. It is not a guarantee: runtime behaviour, values resolved at call time and merchant-side changes are not observable here")
	}
	if out.Calls == 0 {
		notes = append(notes, "the consumer manifest declares no calls, so no impact was measured")
	}
	return notes
}
