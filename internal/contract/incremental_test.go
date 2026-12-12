package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"mapguard/internal/fixture"
	"mapguard/internal/snapshot"
)

func testDoc(key, version string, extraParam bool) string {
	params := `{"name":"q","required":true}`
	if extraParam {
		params += `,{"name":"region","required":true}`
	}
	return fmt.Sprintf(`{"map_key":%q,"host":%q,"version":%q,"action_count":1,`+
		`"requires_login":false,"connect_providers":[],"partial":false,`+
		`"actions":[{"name":"search","kind":"read","params":[%s]}]}`, key, key, version, params)
}

func detailObs(key, payload string, at time.Time) snapshot.Observation {
	sum := sha256.Sum256([]byte(payload))
	return snapshot.Observation{
		Kind: snapshot.KindMapDetail, Status: 200, MapKey: key,
		SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(payload)), FetchedAt: at,
	}
}

func absentObs(key string, at time.Time) snapshot.Observation {
	return snapshot.Observation{Kind: snapshot.KindMapDetail, Status: 404, MapKey: key, FetchedAt: at}
}

// testSnapshot assembles an in-memory snapshot; bodies are indexed by map key.
func testSnapshot(id, coverage string, bodies map[string]string, obs ...snapshot.Observation) snapshot.Snapshot {
	m := snapshot.Manifest{
		FormatVersion: snapshot.FormatVersion, CaptureID: id,
		SourceMode: snapshot.ModeImport, Origin: "synthetic",
		EngineVersion: snapshot.EngineVersion,
		Coverage:      snapshot.Coverage{Status: coverage},
	}
	raw := make(map[string][]byte, len(obs))
	for i := range obs {
		obs[i].File = fmt.Sprintf("raw/%03d.json", i)
		if body, ok := bodies[obs[i].MapKey]; ok && obs[i].Status == 200 {
			raw[obs[i].File] = []byte(body)
		}
	}
	m.Observations = obs
	return snapshot.Snapshot{Dir: "/snapshots/" + id, Manifest: m, Raw: raw}
}

// reference is the pre-optimization path: every map normalized independently
// and every comparable map diffed. The incremental path must match it.
func reference(before, after snapshot.Snapshot, policy Policy) Report {
	return check(before, after, policy, nil, false)
}

func assertSameAsReference(t *testing.T, before, after snapshot.Snapshot, policy Policy) Report {
	t.Helper()
	want := reference(before, after, policy)
	got := Check(before, after, policy)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("incremental report differs from the reference\n got: %+v\nwant: %+v", got, want)
	}
	return got
}

func TestIncrementalMatchesReference(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name   string
		before snapshot.Snapshot
		after  snapshot.Snapshot
	}{
		{
			name:   "identical",
			before: testSnapshot("b", snapshot.CoverageComplete, map[string]string{"a.com": testDoc("a.com", "1.0.0", false)}, detailObs("a.com", testDoc("a.com", "1.0.0", false), at)),
			after:  testSnapshot("c", snapshot.CoverageComplete, map[string]string{"a.com": testDoc("a.com", "1.0.0", false)}, detailObs("a.com", testDoc("a.com", "1.0.0", false), at)),
		},
		{
			// A byte-identical body must still be judged under the key it was
			// requested as, or one map silently answers for another.
			name: "identical body, conflicting identity",
			before: testSnapshot("b", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", false)},
				detailObs("a.com", testDoc("a.com", "1.0.0", false), at)),
			after: testSnapshot("c", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", false), "b.com": testDoc("a.com", "1.0.0", false)},
				detailObs("a.com", testDoc("a.com", "1.0.0", false), at),
				detailObs("b.com", testDoc("a.com", "1.0.0", false), at)),
		},
		{
			// A body with no digest is never assumed unchanged.
			name: "digestless observations",
			before: testSnapshot("b", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", false)},
				snapshot.Observation{Kind: snapshot.KindMapDetail, Status: 200, MapKey: "a.com"}),
			after: testSnapshot("c", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", true)},
				snapshot.Observation{Kind: snapshot.KindMapDetail, Status: 200, MapKey: "a.com"}),
		},
		{
			name: "unchanged but malformed",
			before: testSnapshot("b", snapshot.CoverageComplete, map[string]string{"a.com": `{"map_key":`},
				detailObs("a.com", `{"map_key":`, at)),
			after: testSnapshot("c", snapshot.CoverageComplete, map[string]string{"a.com": `{"map_key":`},
				detailObs("a.com", `{"map_key":`, at)),
		},
		{
			name: "one changed map",
			before: testSnapshot("b", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", false), "b.com": testDoc("b.com", "1.0.0", false)},
				detailObs("a.com", testDoc("a.com", "1.0.0", false), at),
				detailObs("b.com", testDoc("b.com", "1.0.0", false), at)),
			after: testSnapshot("c", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", false), "b.com": testDoc("b.com", "1.0.0", true)},
				detailObs("a.com", testDoc("a.com", "1.0.0", false), at),
				detailObs("b.com", testDoc("b.com", "1.0.0", true), at)),
		},
		{
			name: "map added and confirmed removal",
			before: testSnapshot("b", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", false), "gone.com": testDoc("gone.com", "1.0.0", false)},
				detailObs("a.com", testDoc("a.com", "1.0.0", false), at),
				detailObs("gone.com", testDoc("gone.com", "1.0.0", false), at)),
			after: testSnapshot("c", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", false), "new.com": testDoc("new.com", "1.0.0", false)},
				detailObs("a.com", testDoc("a.com", "1.0.0", false), at),
				detailObs("new.com", testDoc("new.com", "1.0.0", false), at),
				absentObs("gone.com", at), absentObs("gone.com", at.Add(time.Minute))),
		},
		{
			name: "unconfirmed removal",
			before: testSnapshot("b", snapshot.CoverageComplete,
				map[string]string{"gone.com": testDoc("gone.com", "1.0.0", false)},
				detailObs("gone.com", testDoc("gone.com", "1.0.0", false), at)),
			after: testSnapshot("c", snapshot.CoverageComplete,
				map[string]string{}, absentObs("gone.com", at)),
		},
		{
			name: "incomplete candidate",
			before: testSnapshot("b", snapshot.CoverageComplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", false)},
				detailObs("a.com", testDoc("a.com", "1.0.0", false), at)),
			after: testSnapshot("c", snapshot.CoverageIncomplete,
				map[string]string{"a.com": testDoc("a.com", "1.0.0", true)},
				detailObs("a.com", testDoc("a.com", "1.0.0", true), at)),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report := assertSameAsReference(t, tc.before, tc.after, Policy{})
			// A second run on the same snapshots must reuse without drifting.
			assertSameAsReference(t, tc.before, tc.after, Policy{})
			_ = report
		})
	}
}

func TestUnchangedMalformedMapStaysUnknown(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	bad := `{"map_key":`
	before := testSnapshot("b", snapshot.CoverageComplete, map[string]string{"a.com": bad}, detailObs("a.com", bad, at))
	after := testSnapshot("c", snapshot.CoverageComplete, map[string]string{"a.com": bad}, detailObs("a.com", bad, at))

	report := Check(before, after, Policy{})
	if !report.Coverage.Unknown {
		t.Fatal("a malformed payload that is unchanged must still be UNKNOWN")
	}
	found := false
	for _, f := range report.Findings {
		if f.RuleID == RuleContractUnsupported {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing %s: %v", RuleContractUnsupported, report.Findings)
	}
}

func TestStaleCacheIsNotReused(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	base := testSnapshot("b", snapshot.CoverageComplete,
		map[string]string{"a.com": testDoc("a.com", "1.0.0", false)},
		detailObs("a.com", testDoc("a.com", "1.0.0", false), at))

	cache := NewCache()
	cache.Check(base, base, Policy{})

	// The payload changed: the digest changes with it, so the cached entry
	// cannot answer for the new bytes.
	changed := testSnapshot("c", snapshot.CoverageComplete,
		map[string]string{"a.com": testDoc("a.com", "1.0.0", true)},
		detailObs("a.com", testDoc("a.com", "1.0.0", true), at))
	report := cache.Check(base, changed, Policy{})
	if _, ok := rulesOf(report)[RuleParamRequiredAdded]; !ok {
		t.Fatalf("the changed payload was served from the cache: %v", report.Findings)
	}
}

func TestCacheEntriesAreScopedToTheNormalizationVersion(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	s := testSnapshot("b", snapshot.CoverageComplete,
		map[string]string{"a.com": testDoc("a.com", "1.0.0", false)},
		detailObs("a.com", testDoc("a.com", "1.0.0", false), at))

	cache := NewCache()
	cache.Check(s, s, Policy{})
	if len(cache.entries) == 0 {
		t.Fatal("no entry was cached, so the version key proves nothing")
	}
	for key := range cache.entries {
		if !strings.HasPrefix(key, NormalizationVersion+"\x00") {
			t.Fatalf("cache key %q does not carry the normalization version, so a rule change would serve stale results", key)
		}
	}
}

func TestOneChangedMapAmongManyReusesTheRest(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	const maps = 500

	bodies := make(map[string]string, maps)
	var obs []snapshot.Observation
	for i := 0; i < maps; i++ {
		key := fmt.Sprintf("map-%03d.example.com", i)
		body := testDoc(key, "1.0.0", false)
		bodies[key] = body
		obs = append(obs, detailObs(key, body, at))
	}
	before := testSnapshot("b", snapshot.CoverageComplete, bodies, obs...)

	changed := make(map[string]string, maps)
	var afterObs []snapshot.Observation
	for i := 0; i < maps; i++ {
		key := fmt.Sprintf("map-%03d.example.com", i)
		body := testDoc(key, "1.0.0", i == 7)
		changed[key] = body
		afterObs = append(afterObs, detailObs(key, body, at))
	}
	after := testSnapshot("c", snapshot.CoverageComplete, changed, afterObs...)

	cache := NewCache()
	report := cache.Check(before, after, Policy{})
	assertSameAsReference(t, before, after, Policy{})

	stats := cache.Stats()
	if stats.Reused != maps-1 {
		t.Fatalf("reused %d of %d unchanged maps", stats.Reused, maps-1)
	}
	if stats.Parsed != maps+1 {
		t.Fatalf("parsed %d payloads, want %d (the base plus the one changed candidate map)", stats.Parsed, maps+1)
	}
	if len(report.Findings) != 2 {
		t.Fatalf("findings = %v", report.Findings)
	}
}

func TestConcurrentChecksShareOneCache(t *testing.T) {
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	bodies := map[string]string{"a.com": testDoc("a.com", "1.0.0", false), "b.com": testDoc("b.com", "1.0.0", false)}
	before := testSnapshot("b", snapshot.CoverageComplete, bodies,
		detailObs("a.com", bodies["a.com"], at), detailObs("b.com", bodies["b.com"], at))
	after := testSnapshot("c", snapshot.CoverageComplete, bodies,
		detailObs("a.com", bodies["a.com"], at), detailObs("b.com", bodies["b.com"], at))

	want := Check(before, after, Policy{})
	cache := NewCache()
	var wg sync.WaitGroup
	results := make([]Report, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = cache.Check(before, after, Policy{})
		}(i)
	}
	wg.Wait()
	for i := range results {
		if !reflect.DeepEqual(results[i], want) {
			t.Fatalf("concurrent run %d diverged from the single-threaded report", i)
		}
	}
}

func rulesOf(report Report) map[string]Finding {
	out := make(map[string]Finding, len(report.Findings))
	for _, f := range report.Findings {
		out[f.RuleID] = f
	}
	return out
}

// fixtureSnapshot builds a catalogue snapshot from the shared fixture, so the
// reference benchmark compares the same bytes the incremental one does.
func fixtureSnapshot(origin string, changed int) snapshot.Snapshot {
	const maps, actions, params = 2500, 10, 8
	details := fixture.Catalogue(maps, actions, params, changed)
	bodies := make(map[string]string, len(details))
	obs := make([]snapshot.Observation, 0, len(details))
	at := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	keys := make([]string, 0, len(details))
	for key := range details {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		bodies[key] = details[key]
		obs = append(obs, detailObs(key, details[key], at))
	}
	return testSnapshot(origin, snapshot.CoverageComplete, bodies, obs...)
}

// BenchmarkCheckReference measures the pre-optimization path: no normalization
// cache and every comparable map diffed. Run it beside BenchmarkCheckScale to
// get a ratio that is immune to machine load.
func BenchmarkCheckReference(b *testing.B) {
	base := fixtureSnapshot("base", 0)
	policy := Policy{}
	for _, changed := range []int{0, 1, 2500} {
		cand := fixtureSnapshot("cand", changed)
		b.Run(fmt.Sprintf("changed-%d", changed), func(b *testing.B) {
			var findings int
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				findings = len(check(base, cand, policy, nil, false).Findings)
			}
			b.StopTimer()
			b.ReportMetric(float64(findings), "findings")
		})
	}
}
