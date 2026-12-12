package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"mapguard/internal/snapshot"
)

// Check compares two snapshots and reports what changed for an existing
// caller. It never touches the network and its result depends only on the
// snapshots, the policy and the engine version.
func Check(before, after snapshot.Snapshot, policy Policy) Report {
	return NewCache().Check(before, after, policy)
}

// Check is Check, reusing the map normalization this cache already validated.
// Reuse changes only the work done, never the report.
func (c *Cache) Check(before, after snapshot.Snapshot, policy Policy) Report {
	c.index.enable(sharesPayloads(before, after))
	return check(before, after, policy, c, true)
}

// sharesPayloads reports whether the two snapshots have enough map-detail
// payloads in common for a persisted index to pay for reading itself. When a
// catalogue turns over completely there is nothing to reuse, and loading the
// index would only add work to an already expensive run.
func sharesPayloads(before, after snapshot.Snapshot) bool {
	digests := make(map[string]struct{}, len(before.Manifest.Observations))
	for _, obs := range before.Manifest.Observations {
		if obs.Kind == snapshot.KindMapDetail && obs.Status == 200 && obs.SHA256 != "" {
			digests[obs.SHA256] = struct{}{}
		}
	}
	if len(digests) == 0 {
		return false
	}
	total, shared := 0, 0
	for _, obs := range after.Manifest.Observations {
		if obs.Kind != snapshot.KindMapDetail || obs.Status != 200 || obs.SHA256 == "" {
			continue
		}
		total++
		if _, ok := digests[obs.SHA256]; ok {
			shared++
		}
	}
	return total > 0 && shared*2 >= total
}

// check runs the comparison with the incremental shortcuts switchable, so a
// test can obtain the unreused reference and prove the two agree.
func check(before, after snapshot.Snapshot, policy Policy, cache *Cache, reuse bool) Report {
	bc := cache.Normalize(before)
	ac := cache.Normalize(after)
	return buildReport(before, after, bc, ac, policy, reuse)
}

// buildReport turns two already-normalized contracts into a report. Impact uses
// it directly so a single run normalizes each snapshot once.
func buildReport(before, after snapshot.Snapshot, bc, ac Contract, policy Policy, reuse bool) Report {
	r := Report{
		EngineVersion:    snapshot.EngineVersion,
		Command:          "check",
		Base:             before.Dir,
		Candidate:        after.Dir,
		Origin:           ac.Origin,
		SourceMode:       ac.SourceMode,
		BaseCapture:      bc.CaptureID,
		CandidateCapture: ac.CaptureID,
		BaseStatus:       before.Manifest.Coverage.Status,
		CandidateStatus:  after.Manifest.Coverage.Status,
	}

	findings := append(auditFindings(bc), auditFindings(ac)...)
	findings = append(findings, compareContracts(bc, ac, reuse)...)

	cov := ReportCoverage{BaseMaps: len(bc.Maps), CandidateMaps: len(ac.Maps)}
	required := policy.RequireMaps
	if len(required) == 0 {
		for key := range bc.Maps {
			required = append(required, key)
		}
	}
	required = append([]string(nil), required...)
	sort.Strings(required)

	problemMaps := problemScopes(bc)
	for key := range problemScopes(ac) {
		problemMaps[key] = true
	}

	inconclusive := map[string]bool{}
	for _, key := range required {
		beforeMap, inBase := bc.Maps[key]
		afterMap, inCandidate := ac.Maps[key]
		switch {
		case inBase && inCandidate:
			if problemMaps[key] {
				inconclusive[key] = true
				continue
			}
			cov.MapsCompared++
		case inBase && !inCandidate:
			absence, recorded := ac.Absences[key]
			if recorded && absence.Confirmed {
				cov.Removed = append(cov.Removed, key)
				findings = append(findings, newFinding(RuleMapRemoved, Breaking, key, "", "", "map-detail",
					snippetOf(beforeMap.Evidence, pointer("map_key"), `{"map_key":`+strconvString(key)+`}`),
					snippetOf(absence.Observations[len(absence.Observations)-1], pointer("status"), `{"status":404}`),
					"the map key was observed before and two separate 404 responses confirm it is gone; callers using this exact key lose discovery",
					""))
				continue
			}
			inconclusive[key] = true
			explanation := "the map is absent from the candidate and no 404 evidence was recorded for it"
			if recorded {
				explanation = fmt.Sprintf("the map is absent from the candidate with %d 404 observation(s); removal needs a separate confirmation after the cache window", len(absence.Observations))
			}
			findings = append(findings, newFinding(RuleMapAbsenceUnconfirmed, Unknown, key, "", "", "map-detail",
				snippetOf(beforeMap.Evidence, pointer("map_key"), `{"map_key":`+strconvString(key)+`}`), nil,
				explanation, ""))
		case !inBase && inCandidate:
			// The added key is recorded once, below, from the candidate's full
			// key set rather than twice from two different scopes.
			findings = append(findings, newFinding(RuleMapAdded, Info, key, "", "", "map-detail", nil,
				snippetOf(afterMap.Evidence, pointer("map_key"), `{"map_key":`+strconvString(key)+`}`),
				"the map key is new in the candidate; no previous caller is affected by its presence", ""))
		default:
			inconclusive[key] = true
			findings = append(findings, newFinding(RuleCoverageMissing, Unknown, key, "", "", "map-detail", nil, nil,
				"the map key is required by scope but was observed in neither snapshot", ""))
		}
	}

	addedKeys := make([]string, 0, len(ac.Maps))
	for key := range ac.Maps {
		if _, inBase := bc.Maps[key]; !inBase {
			addedKeys = append(addedKeys, key)
		}
	}
	sort.Strings(addedKeys)
	cov.Added = addedKeys
	if !bc.Complete {
		cov.Unknown = true
		cov.Notes = append(cov.Notes, "base capture is incomplete: "+coverageReason(before))
	}
	if !ac.Complete {
		cov.Unknown = true
		cov.Notes = append(cov.Notes, "candidate capture is incomplete: "+coverageReason(after))
	}
	if len(required) == 0 {
		cov.Unknown = true
		cov.Notes = append(cov.Notes, "no map was in scope; a zero-scope check cannot pass")
	}
	for key := range inconclusive {
		cov.Inconclusive = append(cov.Inconclusive, key)
	}
	sort.Strings(cov.Inconclusive)
	for _, f := range findings {
		if f.Severity == Unknown {
			cov.Unknown = true
		}
	}
	if len(cov.Inconclusive) > 0 {
		cov.Unknown = true
	}
	if cov.MapsCompared == 0 && len(cov.Removed) == 0 && len(cov.Added) == 0 {
		cov.Unknown = true
		cov.Notes = append(cov.Notes, "no map was comparable, so nothing was proven either way")
	}
	cov.Notes = dedupeNotes(cov.Notes)

	r.Findings = sortFindings(findings)
	r.Coverage = cov
	return r
}

// Audit reports what one snapshot proves about itself, before any comparison.
func Audit(s snapshot.Snapshot) Report {
	c := Normalize(s)
	r := Report{
		EngineVersion: snapshot.EngineVersion,
		Command:       "audit",
		Base:          s.Dir,
		Origin:        c.Origin,
		SourceMode:    c.SourceMode,
		BaseCapture:   c.CaptureID,
		BaseStatus:    s.Manifest.Coverage.Status,
	}
	findings := auditFindings(c)
	cov := ReportCoverage{BaseMaps: len(c.Maps), CandidateMaps: len(c.Maps), MapsCompared: len(c.Maps)}
	if !c.Complete {
		cov.Unknown = true
		cov.Notes = append(cov.Notes, "capture is incomplete: "+coverageReason(s))
	}
	if len(c.Maps) == 0 && len(c.Pages) == 0 && c.MCP == nil && c.OpenAPI == nil {
		cov.Unknown = true
		cov.Notes = append(cov.Notes, "the snapshot holds no observable contract")
	}
	for _, f := range findings {
		if f.Severity == Unknown {
			cov.Unknown = true
		}
	}
	r.Findings = sortFindings(findings)
	r.Coverage = cov
	return r
}

// Blocking reports whether a policy gate fails on this report.
func (r Report) Blocking(strict bool) bool {
	for _, f := range r.Findings {
		if f.Severity == Breaking {
			return true
		}
		if strict && f.Severity == Review {
			return true
		}
	}
	return false
}

func newFinding(rule string, severity Severity, mapKey, action, param, source string, before, after *Snippet, explanation, witness string) Finding {
	f := Finding{
		RuleID:      rule,
		Severity:    severity,
		MapKey:      mapKey,
		Action:      action,
		Param:       param,
		SourceKind:  source,
		Before:      before,
		After:       after,
		Explanation: explanation,
		Witness:     witness,
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{
		rule, mapKey, action, param, snippetPointer(before), snippetPointer(after),
	}, "\x00")))
	f.ID = rule + "-" + hex.EncodeToString(sum[:])[:12]
	return f
}

func snippetOf(ev Evidence, ptr, jsonText string) *Snippet {
	return &Snippet{Pointer: ptr, JSON: boundedText(jsonText), CaptureID: ev.CaptureID, SHA256: ev.SHA256}
}

func snippetPointer(s *Snippet) string {
	if s == nil {
		return ""
	}
	return s.Pointer
}

func boundedText(s string) string {
	if len(s) <= maxSnippetText {
		return s
	}
	return s[:maxSnippetText] + "..."
}

const maxSnippetText = 240

// textPair renders two long strings so their difference survives bounding.
// Truncating both at the same offset hides the change entirely when a
// description differs only in its tail.
func textPair(beforeEv Evidence, beforePtr, beforeText string, afterEv Evidence, afterPtr, afterText string) (*Snippet, *Snippet) {
	elide := func(s, other string) string {
		shared := 0
		for shared < len(s) && shared < len(other) && s[shared] == other[shared] {
			shared++
		}
		const keep = 48
		if shared <= keep || len(s) <= maxSnippetText {
			return boundedText(s)
		}
		return boundedText("..." + strconv.Itoa(shared) + " shared chars..." + s[shared:])
	}
	return snippetOf(beforeEv, beforePtr, elide(beforeText, afterText)),
		snippetOf(afterEv, afterPtr, elide(afterText, beforeText))
}

func sortFindings(in []Finding) []Finding {
	seen := make(map[string]bool, len(in))
	out := make([]Finding, 0, len(in))
	for _, f := range in {
		if seen[f.ID] {
			continue
		}
		seen[f.ID] = true
		out = append(out, f)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Severity.rank() != b.Severity.rank() {
			return a.Severity.rank() < b.Severity.rank()
		}
		if a.MapKey != b.MapKey {
			return a.MapKey < b.MapKey
		}
		if a.Action != b.Action {
			return a.Action < b.Action
		}
		if a.Param != b.Param {
			return a.Param < b.Param
		}
		if a.RuleID != b.RuleID {
			return a.RuleID < b.RuleID
		}
		return a.ID < b.ID
	})
	return out
}

func problemScopes(c Contract) map[string]bool {
	out := map[string]bool{}
	for _, p := range c.Problems {
		if p.MapKey != "" {
			out[p.MapKey] = true
		}
	}
	return out
}

func coverageReason(s snapshot.Snapshot) string {
	if s.Manifest.Coverage.Reason != "" {
		return s.Manifest.Coverage.Reason
	}
	return "no reason recorded"
}
