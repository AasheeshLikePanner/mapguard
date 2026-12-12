package contract

import (
	"fmt"
	"testing"
)

// The phases are measured apart so a slow total can be attributed: building the
// reverse index, finding the calls a change reaches, judging those calls, and
// assembling the report are different costs and scale differently.

// assertEquivalentToExhaustive proves the fast path and the every-call-against-
// every-finding reference agree before any timing is reported.
func assertEquivalentToExhaustive(tb testing.TB, fx impactFixture) {
	tb.Helper()
	cache := NewCache()
	bc := cache.Normalize(fx.before)
	ac := cache.Normalize(fx.after)
	report := buildReport(fx.before, fx.after, bc, ac, Policy{}, true)
	got := impactKeys(analyseImpact(bc, report, fx.consumers))
	want := naiveImpact(bc, report, fx.consumers)
	if len(got) != len(want) {
		tb.Fatalf("indexed impact found %d affected calls, exhaustive found %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			tb.Fatalf("position %d: indexed=%s exhaustive=%s", i, got[i], want[i])
		}
	}
}

func BenchmarkImpactPhases(b *testing.B) {
	shapes := []struct {
		name    string
		changed int
	}{
		{"sparse-1-changed", 1},
		{"widespread-all-changed", benchMaps},
	}
	for _, shape := range shapes {
		for _, calls := range []int{10000, 100000, 1000000} {
			b.Run(fmt.Sprintf("%s/calls=%d", shape.name, calls), func(b *testing.B) {
				fx := buildImpactWorkload(calls, shape.changed)
				cache := NewCache()
				bc := cache.Normalize(fx.before)
				ac := cache.Normalize(fx.after)
				report := buildReport(fx.before, fx.after, bc, ac, Policy{}, true)
				assertEquivalentToExhaustive(b, fx)

				b.Run("index-build", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						buildCallIndex(fx.consumers.Calls, bc)
					}
				})
				idx, _, _ := buildCallIndex(fx.consumers.Calls, bc)

				b.Run("lookup", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						total := 0
						for _, f := range report.Findings {
							idx.visit(f, func(int32) { total++ })
						}
						_ = total
					}
				})

				b.Run("evaluate", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						n := 0
						for _, f := range report.Findings {
							idx.visit(f, func(call int32) {
								if judge(f, fx.consumers.Calls[call]).present {
									n++
								}
							})
						}
						_ = n
					}
				})

				b.Run("report", func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						analyseImpact(bc, report, fx.consumers)
					}
				})
			})
		}
	}
}
