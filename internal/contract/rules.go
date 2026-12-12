package contract

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Rule identifiers. They are stable: reports and CI baselines refer to them.
const (
	RuleMapRemoved               = "MAP_REMOVED"
	RuleMapAdded                 = "MAP_ADDED"
	RuleMapAbsenceUnconfirmed    = "MAP_ABSENCE_UNCONFIRMED"
	RuleCoverageMissing          = "COVERAGE_MISSING"
	RuleActionRemoved            = "ACTION_REMOVED"
	RuleActionAdded              = "ACTION_ADDED"
	RuleParamRequiredAdded       = "PARAM_REQUIRED_ADDED"
	RuleParamOptionalAdded       = "PARAM_OPTIONAL_ADDED"
	RuleParamRequiredUnknown     = "PARAM_REQUIRED_UNKNOWN"
	RuleParamOptionalToRequired  = "PARAM_OPTIONAL_TO_REQUIRED"
	RuleParamRequiredToOptional  = "PARAM_REQUIRED_TO_OPTIONAL"
	RuleParamRemoved             = "PARAM_REMOVED"
	RuleParamDefaultChanged      = "PARAM_DEFAULT_CHANGED"
	RuleParamDefaultAdded        = "PARAM_DEFAULT_ADDED"
	RuleParamDefaultRemoved      = "PARAM_DEFAULT_REMOVED"
	RuleActionKindReadToWrite    = "ACTION_KIND_READ_TO_WRITE"
	RuleActionKindWriteToRead    = "ACTION_KIND_WRITE_TO_READ"
	RuleActionKindUnsupported    = "ACTION_KIND_UNSUPPORTED"
	RuleActionAuthAddedOrChanged = "ACTION_AUTH_ADDED_OR_CHANGED"
	RuleActionAuthRemoved        = "ACTION_AUTH_REMOVED"
	RuleMapLoginChanged          = "MAP_LOGIN_CHANGED"
	RuleMapProvidersChanged      = "MAP_PROVIDERS_CHANGED"
	RuleOutcomeWorsened          = "OUTCOME_WORSENED"
	RuleOutcomeImproved          = "OUTCOME_IMPROVED"
	RuleOutcomeMissingStepChange = "OUTCOME_MISSING_STEP_CHANGED"
	RuleOutcomeUnsupported       = "OUTCOME_UNSUPPORTED"
	RuleMapPartialChanged        = "MAP_PARTIAL_CHANGED"
	RuleMapVersionUnchanged      = "MAP_VERSION_UNCHANGED"
	RuleMapVersionChanged        = "MAP_VERSION_CHANGED"
	RuleDescriptionChanged       = "DESCRIPTION_CHANGED"
	RuleMapUnknownField          = "MAP_UNKNOWN_FIELD"
)

type comparator struct {
	before Contract
	after  Contract
	seen   map[string]bool
	found  []Finding
}

// compareContracts diffs the maps both snapshots share. With reuse set it skips
// maps proven identical by digest; without it, every comparable map is diffed,
// which is the reference the incremental path must match.
func compareContracts(before, after Contract, reuse bool) []Finding {
	c := &comparator{before: before, after: after, seen: map[string]bool{}}
	keys := make([]string, 0, len(before.Maps))
	for key := range before.Maps {
		if _, ok := after.Maps[key]; ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		if reuse && samePayload(before.Maps[key], after.Maps[key]) {
			continue
		}
		c.compareOne(before.Maps[key], after.Maps[key])
	}
	return c.found
}

// samePayload reports whether both maps were normalized from byte-identical
// response bodies. Comparison reads contract content only, never the capture
// that recorded it, so equal bytes cannot produce a finding; skipping the diff
// removes the work, not a result. An empty digest proves nothing and forces the
// full comparison.
func samePayload(before, after *Map) bool {
	sum := before.Evidence.SHA256
	return sum != "" && sum == after.Evidence.SHA256
}

func (c *comparator) compareOne(before, after *Map) {
	start := len(c.found)
	c.compareFields(before, after)
	c.compareActions(before, after)
	if before.Version.Known() && after.Version.Known() && before.Version.Value == after.Version.Value {
		semantic := false
		for _, f := range c.found[start:] {
			if f.Severity == Breaking || f.Severity == Review {
				semantic = true
			}
		}
		if semantic {
			c.add(newFinding(RuleMapVersionUnchanged, Review, before.Key, "", "", "map-detail",
				snippetOf(before.Evidence, pointer("version"), strconvString(before.Version.Value)),
				snippetOf(after.Evidence, pointer("version"), strconvString(after.Version.Value)),
				"the public map version is unchanged while observed semantics moved; the version may not cover every public field", ""))
		}
	}
}

func (c *comparator) compareFields(before, after *Map) {
	if before.Version.Known() && after.Version.Known() && before.Version.Value != after.Version.Value {
		c.add(newFinding(RuleMapVersionChanged, Info, before.Key, "", "", "map-detail",
			snippetOf(before.Evidence, pointer("version"), strconvString(before.Version.Value)),
			snippetOf(after.Evidence, pointer("version"), strconvString(after.Version.Value)),
			"the map version changed; a bump does not make a break acceptable and a bump alone affects no caller", ""))
	}
	if before.RequiresLogin.Known() && after.RequiresLogin.Known() && before.RequiresLogin.Value != after.RequiresLogin.Value {
		c.add(newFinding(RuleMapLoginChanged, Review, before.Key, "", "", "map-detail",
			snippetOf(before.Evidence, pointer("requires_login"), boolString(before.RequiresLogin.Value)),
			snippetOf(after.Evidence, pointer("requires_login"), boolString(after.RequiresLogin.Value)),
			"the map-level sign-in flag changed; it applies to some actions, so check each action separately", ""))
	}
	if !sameStrings(before.Providers, after.Providers) {
		c.add(newFinding(RuleMapProvidersChanged, Review, before.Key, "", "", "map-detail",
			snippetOf(before.Evidence, pointer("connect_providers"), jsonString(before.Providers)),
			snippetOf(after.Evidence, pointer("connect_providers"), jsonString(after.Providers)),
			"the map-level account provider set changed", ""))
	}
	if before.Partial.Known() && after.Partial.Known() && before.Partial.Value != after.Partial.Value {
		c.add(newFinding(RuleMapPartialChanged, Review, before.Key, "", "", "map-detail",
			snippetOf(before.Evidence, pointer("partial"), boolString(before.Partial.Value)),
			snippetOf(after.Evidence, pointer("partial"), boolString(after.Partial.Value)),
			"the map-level partial flag changed; per-action outcomes carry the caller-visible meaning", ""))
	}
	added := diffStrings(before.UnknownFields, after.UnknownFields)
	if len(added) > 0 {
		c.add(newFinding(RuleMapUnknownField, Info, before.Key, "", "", "map-detail", nil,
			snippetOf(after.Evidence, pointer("map"), jsonString(added)),
			"new map fields appeared that MapGuard does not interpret; evidence is preserved and no rule depends on them", ""))
	}
}

func (c *comparator) compareActions(before, after *Map) {
	for _, name := range before.ActionOrder {
		old := before.Actions[name]
		next, ok := after.Actions[name]
		if !ok {
			c.add(newFinding(RuleActionRemoved, Breaking, before.Key, name, "", "map-detail",
				snippetOf(before.Evidence, pointer("actions", name), actionJSON(old)), nil,
				"the action name was advertised before and is gone from a comparable detail; an existing named call can no longer be discovered",
				"call: "+name+"  // no longer advertised"))
			continue
		}
		c.compareAction(before, after, old, next)
	}
	for _, name := range after.ActionOrder {
		if _, ok := before.Actions[name]; ok {
			continue
		}
		next := after.Actions[name]
		c.add(newFinding(RuleActionAdded, Info, after.Key, name, "", "map-detail", nil,
			snippetOf(after.Evidence, pointer("actions", name), actionJSON(next)),
			"the action is new; its presence alone affects no previous caller", ""))
	}
}

func (c *comparator) compareAction(before, after *Map, old, next *Action) {
	switch {
	case old.Kind.Known() && next.Kind.Known() && old.Kind.Value == next.Kind.Value:
	case old.Kind.Known() && next.Kind.Known() &&
		old.Kind.Value == "read" && next.Kind.Value == "write":
		c.add(newFinding(RuleActionKindReadToWrite, Breaking, before.Key, old.Name, "", "map-detail",
			snippetOf(before.Evidence, pointer("actions", old.Name, "kind"), strconvString(old.Kind.Value)),
			snippetOf(after.Evidence, pointer("actions", next.Name, "kind"), strconvString(next.Kind.Value)),
			"an action previously classified read is now declared write; a caller that only reads must not keep calling it",
			"caller restricted to read actions must drop "+old.Name))
	case old.Kind.Known() && next.Kind.Known() &&
		old.Kind.Value == "write" && next.Kind.Value == "read":
		c.add(newFinding(RuleActionKindWriteToRead, Review, before.Key, old.Name, "", "map-detail",
			snippetOf(before.Evidence, pointer("actions", old.Name, "kind"), strconvString(old.Kind.Value)),
			snippetOf(after.Evidence, pointer("actions", next.Name, "kind"), strconvString(next.Kind.Value)),
			"an action is declared read now; that is not a grant to execute it and does not prove the call has no side effects", ""))
	case old.Kind.Known() && next.Kind.Known():
		c.add(newFinding(RuleActionKindUnsupported, Unknown, before.Key, old.Name, "", "map-detail",
			snippetOf(before.Evidence, pointer("actions", old.Name, "kind"), strconvString(old.Kind.Value)),
			snippetOf(after.Evidence, pointer("actions", next.Name, "kind"), strconvString(next.Kind.Value)),
			"an action kind outside read/write cannot be classified; the affected scope is unknown", ""))
	}

	switch {
	case !old.AuthProvider.Known() && next.AuthProvider.Known():
		c.add(newFinding(RuleActionAuthAddedOrChanged, Breaking, before.Key, old.Name, "", "map-detail",
			snippetOf(before.Evidence, pointer("actions", old.Name), actionJSON(old)),
			snippetOf(after.Evidence, pointer("actions", next.Name, "auth_provider"), strconvString(next.AuthProvider.Value)),
			"the action now requires an account provider it did not declare before; an existing binding may not satisfy it",
			"caller bound to no auth provider must connect "+next.AuthProvider.Value))
	case old.AuthProvider.Known() && !next.AuthProvider.Known():
		c.add(newFinding(RuleActionAuthRemoved, Review, before.Key, old.Name, "", "map-detail",
			snippetOf(before.Evidence, pointer("actions", old.Name, "auth_provider"), strconvString(old.AuthProvider.Value)),
			snippetOf(after.Evidence, pointer("actions", next.Name), actionJSON(next)),
			"the action no longer declares an account provider; the authority change is material but may be an improvement", ""))
	case old.AuthProvider.Known() && next.AuthProvider.Known() && old.AuthProvider.Value != next.AuthProvider.Value:
		c.add(newFinding(RuleActionAuthAddedOrChanged, Breaking, before.Key, old.Name, "", "map-detail",
			snippetOf(before.Evidence, pointer("actions", old.Name, "auth_provider"), strconvString(old.AuthProvider.Value)),
			snippetOf(after.Evidence, pointer("actions", next.Name, "auth_provider"), strconvString(next.AuthProvider.Value)),
			"the account provider changed; an existing account binding may not satisfy the new contract",
			"caller connected to "+old.AuthProvider.Value+" must connect "+next.AuthProvider.Value))
	}

	c.compareOutcome(before, after, old, next)

	if old.Description.Present != next.Description.Present ||
		(old.Description.Known() && next.Description.Known() && old.Description.Value != next.Description.Value) {
		beforeSnip, afterSnip := textPair(before.Evidence, pointer("actions", old.Name, "description"), old.Description.Value,
			after.Evidence, pointer("actions", next.Name, "description"), next.Description.Value)
		c.add(newFinding(RuleDescriptionChanged, Info, before.Key, old.Name, "", "map-detail",
			beforeSnip, afterSnip,
			"the action description changed for an exact-call consumer; no semantics are inferred from text", ""))
	}

	for _, name := range old.ParamOrder {
		oldParam := old.Params[name]
		nextParam, ok := next.Params[name]
		if !ok {
			c.add(newFinding(RuleParamRemoved, Breaking, before.Key, old.Name, name, "map-detail",
				snippetOf(before.Evidence, pointer("actions", old.Name, "params", name), paramJSON(oldParam)), nil,
				"the parameter was published before; consumers requiring the published parameter contract can no longer supply it by name",
				"{"+name+": <"+name+">}  // old named argument"))
			continue
		}
		c.compareParam(before, after, old, next, oldParam, nextParam)
	}
	for _, name := range next.ParamOrder {
		if _, ok := old.Params[name]; ok {
			continue
		}
		param := next.Params[name]
		base := snippetOf(after.Evidence, pointer("actions", next.Name, "params", name), paramJSON(param))
		switch {
		case !param.Required.Known():
			c.add(newFinding(RuleParamRequiredUnknown, Unknown, before.Key, old.Name, name, "map-detail", nil, base,
				"a parameter was added without a required flag; whether an existing caller may omit it is unproven", ""))
		case param.Required.Value:
			c.add(newFinding(RuleParamRequiredAdded, Breaking, before.Key, old.Name, name, "map-detail", nil, base,
				"a parameter was added as explicitly required; a call that was valid before can omit it"+
					defaultNote(param),
				omissionWitness(old, name)))
		default:
			c.add(newFinding(RuleParamOptionalAdded, Info, before.Key, old.Name, name, "map-detail", nil, base,
				"a parameter was added as explicitly optional; callers that omit it are unaffected as declared", ""))
		}
	}
}

func (c *comparator) compareParam(before, after *Map, old, next *Action, oldParam, nextParam *Param) {
	baseBefore := snippetOf(before.Evidence, pointer("actions", old.Name, "params", oldParam.Name), paramJSON(oldParam))
	baseAfter := snippetOf(after.Evidence, pointer("actions", next.Name, "params", nextParam.Name), paramJSON(nextParam))

	if oldParam.Required.Known() && nextParam.Required.Known() && oldParam.Required.Value != nextParam.Required.Value {
		rule, severity := RuleParamRequiredToOptional, Info
		explanation := "an explicitly required parameter became optional; existing callers can keep sending it"
		if nextParam.Required.Value {
			rule, severity = RuleParamOptionalToRequired, Breaking
			explanation = "an optional parameter became required; a call that omitted it can no longer do so"
		}
		c.add(newFinding(rule, severity, before.Key, old.Name, oldParam.Name, "map-detail", baseBefore, baseAfter, explanation,
			func() string {
				if severity == Breaking {
					return omissionWitness(old, oldParam.Name)
				}
				return ""
			}()))
	} else if !oldParam.Required.Known() && nextParam.Required.Known() && nextParam.Required.Value {
		c.add(newFinding(RuleParamRequiredUnknown, Unknown, before.Key, old.Name, oldParam.Name, "map-detail", baseBefore, baseAfter,
			"the parameter is required now but its previous required flag is unknown, so an omission witness cannot be shown", ""))
	}

	oldDefault, oldHas := paramDefault(oldParam)
	newDefault, newHas := paramDefault(nextParam)
	switch {
	case !oldHas && newHas:
		c.add(newFinding(RuleParamDefaultAdded, Review, before.Key, old.Name, oldParam.Name, "map-detail", baseBefore, baseAfter,
			"a default appeared; a caller that omits the parameter may now behave differently", ""))
	case oldHas && !newHas:
		c.add(newFinding(RuleParamDefaultRemoved, Review, before.Key, old.Name, oldParam.Name, "map-detail", baseBefore, baseAfter,
			"a default disappeared; a caller that omitted the parameter may now be rejected or behave differently", ""))
	case oldHas && newHas && oldDefault != newDefault:
		c.add(newFinding(RuleParamDefaultChanged, Review, before.Key, old.Name, oldParam.Name, "map-detail",
			snippetOf(before.Evidence, pointer("actions", old.Name, "params", oldParam.Name, "default"), oldDefault),
			snippetOf(after.Evidence, pointer("actions", next.Name, "params", nextParam.Name, "default"), newDefault),
			"the default changed; callers that omit the parameter are affected even when required flags do not move", ""))
	}

	if oldParam.Description.Known() && nextParam.Description.Known() && oldParam.Description.Value != nextParam.Description.Value {
		beforeSnip, afterSnip := textPair(before.Evidence, pointer("actions", old.Name, "params", oldParam.Name, "description"), oldParam.Description.Value,
			after.Evidence, pointer("actions", next.Name, "params", nextParam.Name, "description"), nextParam.Description.Value)
		c.add(newFinding(RuleDescriptionChanged, Info, before.Key, old.Name, oldParam.Name, "map-detail",
			beforeSnip, afterSnip,
			"the parameter description changed for an exact-call consumer; no semantics are inferred from text", ""))
	}
}

func (c *comparator) compareOutcome(before, after *Map, old, next *Action) {
	oldStatus, oldKnown := outcomeStatus(old)
	newStatus, newKnown := outcomeStatus(next)
	if !oldKnown || !newKnown {
		if old.Outcome.Present != next.Outcome.Present || old.Outcome.Null != next.Outcome.Null {
			c.add(newFinding(RuleOutcomeUnsupported, Unknown, before.Key, old.Name, "", "map-detail",
				snippetOf(before.Evidence, pointer("actions", old.Name, "outcome"), outcomeJSON(old)),
				snippetOf(after.Evidence, pointer("actions", next.Name, "outcome"), outcomeJSON(next)),
				"the published outcome is not interpretable, so capability change cannot be decided", ""))
		}
		return
	}
	if oldStatus == newStatus {
		if old.Outcome.Known() && next.Outcome.Known() &&
			old.Outcome.Value.MissingStep.Known() && next.Outcome.Value.MissingStep.Known() &&
			old.Outcome.Value.MissingStep.Value != next.Outcome.Value.MissingStep.Value {
			c.add(newFinding(RuleOutcomeMissingStepChange, Review, before.Key, old.Name, "", "map-detail",
				snippetOf(before.Evidence, pointer("actions", old.Name, "outcome", "missing_step"), strconvString(old.Outcome.Value.MissingStep.Value)),
				snippetOf(after.Evidence, pointer("actions", next.Name, "outcome", "missing_step"), strconvString(next.Outcome.Value.MissingStep.Value)),
				"the action still stops short of its job but names a different missing step", ""))
		}
		return
	}
	rule, severity := RuleOutcomeImproved, Info
	explanation := "the advertised ability to finish the job improved"
	if outcomeRank(newStatus) > outcomeRank(oldStatus) {
		rule, severity = RuleOutcomeWorsened, Breaking
		explanation = "the advertised ability to finish the job got worse: " + oldStatus + " became " + newStatus
	}
	c.add(newFinding(rule, severity, before.Key, old.Name, "", "map-detail",
		snippetOf(before.Evidence, pointer("actions", old.Name, "outcome"), outcomeJSON(old)),
		snippetOf(after.Evidence, pointer("actions", next.Name, "outcome"), outcomeJSON(next)),
		explanation, ""))
}

func outcomeStatus(a *Action) (string, bool) {
	if !a.Outcome.Present {
		return "complete", true
	}
	if !a.Outcome.Known() {
		return "", false
	}
	switch a.Outcome.Value.Status {
	case "complete", "partial", "unavailable":
		return a.Outcome.Value.Status, true
	}
	return "", false
}

func outcomeRank(status string) int {
	switch status {
	case "complete":
		return 0
	case "partial":
		return 1
	default:
		return 2
	}
}

// omissionWitness shows the symbolic call shape that was valid before the
// change and omits the newly required name. Placeholders only: it is not a
// live call, and it validates against parameter presence, not the merchant.
func omissionWitness(before *Action, omit string) string {
	parts := make([]string, 0, len(before.ParamOrder))
	for _, name := range before.ParamOrder {
		param := before.Params[name]
		if name == omit || !param.Required.Known() || !param.Required.Value {
			continue
		}
		parts = append(parts, name+": <"+name+">")
	}
	return "{" + strings.Join(parts, ", ") + "}  // omits " + omit
}

func defaultNote(p *Param) string {
	if !p.HasDefault {
		return ""
	}
	return " even though a default exists (" + boundedText(canonicalDefault(p.Default)) + "); provider behaviour for an omitted required parameter is unproven"
}

func paramDefault(p *Param) (string, bool) {
	if p.HasDefault {
		return boundedText(canonicalDefault(p.Default)), true
	}
	if p.DefaultNull {
		return "null", true
	}
	return "", false
}

func paramJSON(p *Param) string {
	var sb strings.Builder
	sb.WriteString(`{"name":`)
	sb.WriteString(strconvString(p.Name))
	if p.Required.Present {
		if p.Required.Null {
			sb.WriteString(`,"required":null`)
		} else if p.Required.Value {
			sb.WriteString(`,"required":true`)
		} else {
			sb.WriteString(`,"required":false`)
		}
	}
	if p.HasDefault {
		sb.WriteString(`,"default":`)
		sb.Write(p.Default)
	} else if p.DefaultNull {
		sb.WriteString(`,"default":null`)
	}
	sb.WriteString("}")
	return boundedText(sb.String())
}

func actionJSON(a *Action) string {
	var sb strings.Builder
	sb.WriteString(`{"name":`)
	sb.WriteString(strconvString(a.Name))
	if a.Kind.Known() {
		sb.WriteString(`,"kind":`)
		sb.WriteString(strconvString(a.Kind.Value))
	}
	if a.AuthProvider.Known() {
		sb.WriteString(`,"auth_provider":`)
		sb.WriteString(strconvString(a.AuthProvider.Value))
	}
	if a.Outcome.Known() {
		sb.WriteString(`,"outcome":`)
		sb.WriteString(outcomeJSON(a))
	}
	sb.WriteString(`,"params":`)
	names := make([]string, 0, len(a.Params))
	for name := range a.Params {
		names = append(names, name)
	}
	sort.Strings(names)
	sb.WriteString(jsonString(names))
	sb.WriteString("}")
	return boundedText(sb.String())
}

func outcomeJSON(a *Action) string {
	if !a.Outcome.Known() {
		return "null"
	}
	var sb strings.Builder
	sb.WriteString(`{"status":`)
	sb.WriteString(strconvString(a.Outcome.Value.Status))
	if a.Outcome.Value.MissingStep.Known() {
		sb.WriteString(`,"missing_step":`)
		sb.WriteString(strconvString(a.Outcome.Value.MissingStep.Value))
	}
	sb.WriteString("}")
	return boundedText(sb.String())
}

func (c *comparator) add(f Finding) {
	if c.seen[f.ID] {
		return
	}
	c.seen[f.ID] = true
	c.found = append(c.found, f)
}

func strconvString(s string) string {
	out, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(out)
}

func boolString(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

func jsonString(v any) string {
	out, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%v", v)
	}
	return string(out)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func diffStrings(before, after []string) []string {
	seen := make(map[string]bool, len(before))
	for _, s := range before {
		seen[s] = true
	}
	var out []string
	for _, s := range after {
		if !seen[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
