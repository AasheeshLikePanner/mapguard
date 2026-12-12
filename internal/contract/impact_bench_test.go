package contract

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"mapguard/internal/snapshot"
)

// impactFixture builds one base/candidate pair plus a consumer manifest so a
// benchmark measures analysis rather than data construction.
type impactFixture struct {
	before, after snapshot.Snapshot
	consumers     Consumers
}

const (
	benchMaps    = 2500
	benchActions = 10
	benchParams  = 8
)

// buildImpactWorkload assembles the catalogue once per shape. changed is how
// many maps differ; fanout is how many calls are aimed at each changed action.
func buildImpactWorkload(calls, changed int) impactFixture {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	baseBodies := map[string]string{}
	candBodies := map[string]string{}
	for m := 0; m < benchMaps; m++ {
		key := fmt.Sprintf("map-%04d.example.com", m)
		baseBodies[key] = benchDoc(key, false)
		candBodies[key] = benchDoc(key, m < changed)
	}
	var baseObs, candObs []snapshot.Observation
	for key := range baseBodies {
		baseObs = append(baseObs, detailObs(key, baseBodies[key], at))
		candObs = append(candObs, detailObs(key, candBodies[key], at))
	}
	before := testSnapshot("cap-base", "complete", baseBodies, baseObs...)
	after := testSnapshot("cap-cand", "complete", candBodies, candObs...)

	// One call in ten targets the changed action so the index has real work,
	// and every other call sits on an untouched map.
	consumers := Consumers{Calls: make([]Call, 0, calls)}
	query := literal("q", "value")
	for i := 0; i < calls; i++ {
		wf := fmt.Sprintf("workflow-%05d", i/4)
		if i%10 == 0 {
			consumers.Calls = append(consumers.Calls, Call{
				Workflow: wf, MapKey: "map-0000.example.com", Action: "action_00",
				Inputs: []Input{query},
			})
			continue
		}
		consumers.Calls = append(consumers.Calls, Call{
			Workflow: wf,
			MapKey:   fmt.Sprintf("map-%04d.example.com", i%benchMaps),
			Action:   fmt.Sprintf("action_%02d", (i/benchMaps)%benchActions),
			Inputs:   []Input{query},
		})
	}
	return impactFixture{before: before, after: after, consumers: consumers}
}

// benchDoc builds a map with benchActions actions, each with benchParams
// parameters. The candidate adds one required parameter to action_00 when
// extra is set, which is the single changing contract the workload measures.
func benchDoc(key string, extra bool) string {
	actions := make([]string, 0, benchActions)
	for a := 0; a < benchActions; a++ {
		params := make([]string, 0, benchParams+1)
		for p := 0; p < benchParams; p++ {
			required := "false"
			if p == 0 {
				required = "true"
			}
			params = append(params, fmt.Sprintf(`{"name":"param_%02d","required":%s}`, p, required))
		}
		if extra && a == 0 {
			params = append(params, `{"name":"region","required":true}`)
		}
		actions = append(actions, fmt.Sprintf(
			`{"name":"action_%02d","kind":"read","params":[%s]}`, a, strings.Join(params, ",")))
	}
	return fmt.Sprintf(`{"map_key":%q,"host":%q,"version":"1.0.0","action_count":%d,`+
		`"requires_login":false,"connect_providers":[],"partial":false,`+
		`"actions":[%s]}`, key, key, benchActions, strings.Join(actions, ","))
}

func BenchmarkImpactAnalysis(b *testing.B) {
	for _, calls := range []int{10000, 100000, 1000000} {
		b.Run(fmt.Sprintf("calls=%d", calls), func(b *testing.B) {
			fx := buildImpactWorkload(calls, 1)
			report := NewCache().Check(fx.before, fx.after, Policy{})
			bc := NewCache().Normalize(fx.before)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				analyseImpact(bc, report, fx.consumers)
			}
			b.StopTimer()
			got := analyseImpact(bc, report, fx.consumers)
			if got.Calls != calls {
				b.Fatalf("counted %d calls, want %d", got.Calls, calls)
			}
		})
	}
}

// BenchmarkImpactScaling measures the property that matters: when one action
// changes, the analysis cost must follow the number of affected calls, not the
// size of the manifest. Compare ns/op across the three sizes to see which.
func BenchmarkImpactScaling(b *testing.B) {
	for _, calls := range []int{10000, 100000, 1000000} {
		b.Run(fmt.Sprintf("calls=%d", calls), func(b *testing.B) {
			fx := buildImpactWorkload(calls, 1)
			report := NewCache().Check(fx.before, fx.after, Policy{})
			bc := NewCache().Normalize(fx.before)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				analyseImpact(bc, report, fx.consumers)
			}
		})
	}
}

// BenchmarkImpactWidespread measures the opposite shape: every map changes, so
// nearly every call has to be evaluated. This is the worst case for the index.
func BenchmarkImpactWidespread(b *testing.B) {
	for _, calls := range []int{10000, 100000} {
		b.Run(fmt.Sprintf("calls=%d", calls), func(b *testing.B) {
			fx := buildImpactWorkload(calls, benchMaps)
			report := NewCache().Check(fx.before, fx.after, Policy{})
			bc := NewCache().Normalize(fx.before)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				analyseImpact(bc, report, fx.consumers)
			}
		})
	}
}

// TestImpactPeakMemory records the allocation cost of a full analysis so a
// regression is visible rather than assumed.
func TestImpactPeakMemory(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 2,500-map catalogue")
	}
	fx := buildImpactWorkload(100000, 1)
	report := NewCache().Check(fx.before, fx.after, Policy{})
	bc := NewCache().Normalize(fx.before)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	got := analyseImpact(bc, report, fx.consumers)
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)

	t.Logf("100,000 calls, 1 changed map")
	t.Logf("  analysis        %s", elapsed.Round(time.Microsecond))
	t.Logf("  allocated       %.1f MiB", float64(after.TotalAlloc-before.TotalAlloc)/(1<<20))
	t.Logf("  allocations     %d", after.Mallocs-before.Mallocs)
	t.Logf("  live heap       %.1f MiB", float64(after.HeapAlloc)/(1<<20))
	t.Logf("  classes         %d incompatible, %d compatible, %d review, %d unknown, %d unaffected",
		got.Counts.Incompatible, got.Counts.Compatible, got.Counts.Review,
		got.Counts.Unknown, got.Counts.Unaffected)
	if sum := got.Counts.Incompatible + got.Counts.Compatible + got.Counts.Review +
		got.Counts.Unknown + got.Counts.Unaffected; sum != got.Calls {
		t.Fatalf("counts sum to %d, want %d", sum, got.Calls)
	}
}
