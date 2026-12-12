package contract_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mapguard/internal/contract"
	"mapguard/internal/fixture"
	"mapguard/internal/snapshot"
)

// scaleWorkload is the published shape: 2,500 maps, 25,000 actions and
// 200,000 parameters.
const (
	scaleMaps    = 2500
	scaleActions = 10
	scaleParams  = 8
)

// changeScenarios walk the catalogue from untouched to completely rewritten.
var changeScenarios = []struct {
	name    string
	changed int
}{
	{"identical", 0},
	{"single-change", 1},
	{"small-update", 25},
	{"moderate-update", 250},
	{"full-update", scaleMaps},
}

func scaleSnapshot(origin string, changed int) snapshot.Snapshot {
	return snap(origin, snapshot.CoverageComplete, fixture.Catalogue(scaleMaps, scaleActions, scaleParams, changed))
}

// BenchmarkCheckScale compares the catalogue in memory. cold builds a fresh
// cache for every comparison, so only base-to-candidate reuse counts; warm
// reuses a cache primed by an earlier comparison.
func BenchmarkCheckScale(b *testing.B) {
	base := scaleSnapshot("base", 0)
	policy := contract.Policy{}
	for _, sc := range changeScenarios {
		cand := scaleSnapshot("cand", sc.changed)
		for _, warm := range []bool{false, true} {
			name := "cold"
			if warm {
				name = "warm"
			}
			b.Run(sc.name+"/"+name, func(b *testing.B) {
				cache := contract.NewCache()
				if warm {
					cache.Check(base, cand, policy)
				}
				var findings, reused int
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if !warm {
						cache = contract.NewCache()
					}
					report := cache.Check(base, cand, policy)
					findings = len(report.Findings)
					reused = cache.Stats().Reused
				}
				b.StopTimer()
				b.ReportMetric(float64(findings), "findings")
				b.ReportMetric(float64(reused), "reused")
			})
		}
	}
}

// BenchmarkCheckCLIPath measures the real end-to-end path: load both snapshots
// from disk, verify their digests, then compare.
func BenchmarkCheckCLIPath(b *testing.B) {
	root := b.TempDir()
	before := filepath.Join(root, "base")
	after := filepath.Join(root, "cand")
	if err := fixture.Write(before, "cap-base", scaleMaps, scaleActions, scaleParams, 0); err != nil {
		b.Fatal(err)
	}
	if err := fixture.Write(after, "cap-cand", scaleMaps, scaleActions, scaleParams, 1); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bStart, err := snapshot.Load(before)
		if err != nil {
			b.Fatal(err)
		}
		cStart, err := snapshot.Load(after)
		if err != nil {
			b.Fatal(err)
		}
		contract.Check(bStart, cStart, contract.Policy{})
	}
}

// TestScaleFindsExactlyTheInjectedChange guards the benchmark fixture: speed
// without a correct answer would prove nothing.
func TestScaleFindsExactlyTheInjectedChange(t *testing.T) {
	if testing.Short() {
		t.Skip("the 200,000-parameter fixture is skipped under -short")
	}
	base := scaleSnapshot("base", 0)
	same := scaleSnapshot("cand", 0)
	if report := contract.Check(base, same, contract.Policy{}); len(report.Findings) != 0 {
		t.Fatalf("identical 200k-parameter catalogues produced %d findings: %s",
			len(report.Findings), report.Findings[0].RuleID)
	}

	report := contract.Check(base, scaleSnapshot("cand", 1), contract.Policy{})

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
	if report.Coverage.MapsCompared != scaleMaps || report.Coverage.Unknown {
		t.Fatalf("coverage = %+v", report.Coverage)
	}
	t.Logf("peak RSS after comparing %d maps x %d actions x %d params: %.1f MiB (%s)",
		scaleMaps, scaleActions, scaleParams, peakRSSMiB(), peakRSSSource)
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
