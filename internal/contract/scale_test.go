package contract_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"mapguard/internal/contract"
	"mapguard/internal/snapshot"
)

// syntheticCatalogue builds the load shape the brief specifies:
// maps x actions x params, with every parameter carrying a required flag.
func syntheticCatalogue(maps, actions, params int, mutate bool) map[string]string {
	out := make(map[string]string, maps)
	for m := 0; m < maps; m++ {
		key := fmt.Sprintf("map-%04d.example.com", m)
		doc := map[string]any{
			"map_key": key, "host": key, "name": key,
			"version": "1.0.0", "action_count": actions,
			"requires_login": false, "connect_providers": []string{}, "partial": false,
		}
		list := make([]any, 0, actions)
		for a := 0; a < actions; a++ {
			action := map[string]any{
				"name": fmt.Sprintf("action_%02d", a),
				"kind": "read",
			}
			plist := make([]any, 0, params+1)
			for p := 0; p < params; p++ {
				plist = append(plist, map[string]any{
					"name":     fmt.Sprintf("param_%02d", p),
					"required": p == 0,
					"default":  json.Number(fmt.Sprint(p)),
				})
			}
			if mutate && m == 0 && a == 0 {
				plist = append(plist, map[string]any{
					"name": "param_extra", "required": true,
				})
			}
			action["params"] = plist
			list = append(list, action)
		}
		doc["actions"] = list
		blob, err := json.Marshal(doc)
		if err != nil {
			panic(err)
		}
		out[key] = string(blob)
	}
	return out
}

func BenchmarkCheckScale(b *testing.B) {
	cases := []struct {
		name    string
		mutated bool
	}{
		{"identical", false},
		{"one-required-param-added", true},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			base := snap("base", snapshot.CoverageComplete, syntheticCatalogue(2500, 10, 8, false))
			cand := snap("cand", snapshot.CoverageComplete, syntheticCatalogue(2500, 10, 8, tc.mutated))

			var findings int
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				report := contract.Check(base, cand, contract.Policy{})
				findings = len(report.Findings)
			}
			b.StopTimer()
			b.ReportMetric(float64(findings), "findings")
		})
	}
}

// TestScaleFindsExactlyTheInjectedChange guards the benchmark fixture: speed
// without a correct answer would prove nothing.
func TestScaleFindsExactlyTheInjectedChange(t *testing.T) {
	if testing.Short() {
		t.Skip("the 200,000-parameter fixture is skipped under -short")
	}
	base := snap("base", snapshot.CoverageComplete, syntheticCatalogue(2500, 10, 8, false))
	same := snap("cand", snapshot.CoverageComplete, syntheticCatalogue(2500, 10, 8, false))
	if report := contract.Check(base, same, contract.Policy{}); len(report.Findings) != 0 {
		t.Fatalf("identical 200k-parameter catalogues produced %d findings: %s",
			len(report.Findings), report.Findings[0].RuleID)
	}

	mutated := snap("cand", snapshot.CoverageComplete, syntheticCatalogue(2500, 10, 8, true))
	report := contract.Check(base, mutated, contract.Policy{})

	var required *contract.Finding
	for i := range report.Findings {
		if report.Findings[i].RuleID == contract.RuleParamRequiredAdded {
			required = &report.Findings[i]
		}
	}
	if required == nil {
		t.Fatalf("mutated catalogue did not report the injected change: %v", keysOf(report))
	}
	if required.Param != "param_extra" || required.MapKey != "map-0000.example.com" {
		t.Fatalf("wrong identity: %+v", required)
	}
	if !strings.Contains(required.Witness, "omits param_extra") {
		t.Fatalf("witness = %q", required.Witness)
	}
	// The version is pinned in the fixture, so the version rule must fire too.
	if len(report.Findings) != 2 {
		t.Fatalf("mutated catalogue produced %d findings, want the break plus the unchanged-version review: %v",
			len(report.Findings), keysOf(report))
	}
	wantSeverity(t, report, contract.RuleMapVersionUnchanged, contract.Review)
	if report.Coverage.MapsCompared != 2500 || report.Coverage.Unknown {
		t.Fatalf("coverage = %+v", report.Coverage)
	}
	t.Logf("peak RSS after comparing 2,500 maps x 10 actions x 8 params: %.1f MiB (%s)",
		peakRSSMiB(), peakRSSSource)
}

func wantSeverity(t *testing.T, report contract.Report, rule string, severity contract.Severity) {
	t.Helper()
	for _, finding := range report.Findings {
		if finding.RuleID == rule {
			if finding.Severity != severity {
				t.Fatalf("%s severity = %s, want %s", rule, finding.Severity, severity)
			}
			return
		}
	}
	t.Fatalf("missing rule %s in %v", rule, keysOf(report))
}

const peakRSSSource = "/proc/self/status VmHWM"

// peakRSSMiB reports the process high-water mark so the scale claim is
// measured rather than asserted. Zero means the platform does not expose it.
func peakRSSMiB() float64 {
	blob, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(blob), "\n") {
		if !strings.HasPrefix(line, "VmHWM:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			return 0
		}
		return kb / 1024
	}
	return 0
}
