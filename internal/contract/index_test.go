package contract

import (
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"mapguard/internal/snapshot"
)

func indexDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "index")
}

func indexFile(t *testing.T, dir string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.idx"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("no index file in %s (err=%v)", dir, err)
	}
	return matches[0]
}

func atTime() time.Time { return time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC) }

func pair(version string, extra bool) (snapshot.Snapshot, snapshot.Snapshot) {
	at := atTime()
	body := testDoc("a.com", version, extra)
	before := testSnapshot("cap-base", snapshot.CoverageComplete,
		map[string]string{"a.com": body}, detailObs("a.com", body, at))
	after := testSnapshot("cap-cand", snapshot.CoverageComplete,
		map[string]string{"a.com": body}, detailObs("a.com", body, at))
	return before, after
}

// TestIndexEquivalence is the contract the whole feature rests on: an index
// changes the work done and nothing else.
func TestIndexEquivalence(t *testing.T) {
	at := atTime()
	bodies := map[string]string{
		"a.com": testDoc("a.com", "1.0.0", false),
		"b.com": testDoc("b.com", "1.0.0", false),
	}
	var obs []snapshot.Observation
	for key, body := range bodies {
		obs = append(obs, detailObs(key, body, at))
	}
	before := testSnapshot("cap-base", snapshot.CoverageComplete, bodies, obs...)

	changed := map[string]string{
		"a.com": testDoc("a.com", "1.0.0", false),
		"b.com": testDoc("b.com", "1.0.0", true),
	}
	var candObs []snapshot.Observation
	for key, body := range changed {
		candObs = append(candObs, detailObs(key, body, at))
	}
	after := testSnapshot("cap-cand", snapshot.CoverageComplete, changed, candObs...)

	want := reference(before, after, Policy{})
	dir := indexDir(t)

	cache, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := cache.Check(before, after, Policy{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("first indexed run differs from the reference\n got: %+v\nwant: %+v", got, want)
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}

	// Second process: everything comes off disk.
	second, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := second.Check(before, after, Policy{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("warm indexed run differs from the reference\n got: %+v\nwant: %+v", got, want)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCorruptIndexIsDiscarded(t *testing.T) {
	before, after := pair("1.0.0", false)
	want := reference(before, after, Policy{})
	dir := indexDir(t)

	cache, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	cache.Check(before, after, Policy{})
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}

	// Flip a byte in the middle of the file, leaving its length intact.
	path := indexFile(t, dir)
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	blob[len(blob)/2] ^= 0xff
	if err := os.WriteFile(path, blob, 0o644); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Assert before comparing: the load must reject the corrupt file outright
	// rather than silently trusting whatever survived.
	reopened.index.load()
	if len(reopened.index.entries) != 0 {
		t.Fatalf("a corrupt index was trusted: %d entries survived", len(reopened.index.entries))
	}
	if got := reopened.Check(before, after, Policy{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("a corrupt index changed the report")
	}
}

func TestTruncatedIndexIsDiscarded(t *testing.T) {
	before, after := pair("1.0.0", false)
	want := reference(before, after, Policy{})
	dir := indexDir(t)

	cache, _ := OpenCache(dir)
	cache.Check(before, after, Policy{})
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}

	path := indexFile(t, dir)
	blob, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, blob[:len(blob)/2], 0o644); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Check(before, after, Policy{}); !reflect.DeepEqual(got, want) {
		t.Fatal("a truncated index changed the report")
	}
}

func TestStaleVersionIsRejected(t *testing.T) {
	for _, tc := range []struct {
		name string
		body indexBody
		want bool
	}{
		{"current", indexBody{Format: IndexFormatVersion, Normalization: NormalizationVersion}, true},
		{"other normalization", indexBody{Format: IndexFormatVersion, Normalization: "0"}, false},
		{"other format", indexBody{Format: IndexFormatVersion + 1, Normalization: NormalizationVersion}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blob := encodeIndexForTest(t, tc.body)
			_, _, err := decodeIndex(blob)
			if (err == nil) != tc.want {
				t.Fatalf("decodeIndex err = %v, want accepted=%v", err, tc.want)
			}
		})
	}
}

// TestIndexKeyedByMapKey guards the identity-conflict case: identical bytes
// requested as a different map must not be answered from the index.
func TestIndexKeyedByMapKey(t *testing.T) {
	dir := indexDir(t)
	ix, err := openIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	ix.enable(true)
	ix.put("deadbeef", "a.com", &Map{Key: "a.com"}, nil)
	if _, ok := ix.get("deadbeef", "b.com"); ok {
		t.Fatal("the index answered for a map key it never stored")
	}
	if _, ok := ix.get("deadbeef", "a.com"); !ok {
		t.Fatal("the index lost an entry it stored")
	}
}

func TestIndexIsBounded(t *testing.T) {
	dir := indexDir(t)
	ix, err := openIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	ix.enable(true)
	for i := 0; i < maxEntries+50; i++ {
		ix.put("digest", string(rune('a'+i%26))+string(rune(i)), &Map{Key: "k"}, nil)
	}
	if len(ix.entries) > maxEntries {
		t.Fatalf("index grew to %d entries, bound is %d", len(ix.entries), maxEntries)
	}
	if len(ix.order) != len(ix.entries) {
		t.Fatalf("order and entries disagree: %d vs %d", len(ix.order), len(ix.entries))
	}
}

// TestInterruptedWriteKeepsPreviousIndex leaves a partial temporary file
// behind, as a crash during flush would.
func TestInterruptedWriteKeepsPreviousIndex(t *testing.T) {
	before, after := pair("1.0.0", false)
	want := reference(before, after, Policy{})
	dir := indexDir(t)

	cache, _ := OpenCache(dir)
	cache.Check(before, after, Policy{})
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".index-crashed.tmp"), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Check(before, after, Policy{}); !reflect.DeepEqual(got, want) {
		t.Fatal("a stray temporary file changed the report")
	}
	if len(reopened.index.entries) == 0 {
		t.Fatal("a stray temporary file stopped the good index from loading")
	}
}

// TestDisjointCataloguesSkipIndex proves the guard that keeps a full turnover
// from paying for an index it cannot use.
func TestDisjointCataloguesSkipIndex(t *testing.T) {
	at := atTime()
	other := testDoc("z.com", "1.0.0", false)
	base := testSnapshot("cap-base", snapshot.CoverageComplete,
		map[string]string{"a.com": testDoc("a.com", "1.0.0", false)},
		detailObs("a.com", testDoc("a.com", "1.0.0", false), at))
	cand := testSnapshot("cap-cand", snapshot.CoverageComplete,
		map[string]string{"z.com": other}, detailObs("z.com", other, at))

	if sharesPayloads(base, cand) {
		t.Fatal("disjoint catalogues were reported as sharing payloads")
	}
	if !sharesPayloads(base, base) {
		t.Fatal("identical snapshots were reported as sharing nothing")
	}

	dir := indexDir(t)
	cache, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	cache.Check(base, cand, Policy{})
	if cache.index.loaded {
		t.Fatal("the index was read for a catalogue it cannot help")
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.idx")); len(matches) != 0 {
		t.Fatalf("a useless index was written: %v", matches)
	}
}

// TestFullChurnSkipsIndex covers the case that regressed: every map key is
// still present, but no payload is shared. The index cannot help, so it must
// not be read and must not be written.
func TestFullChurnSkipsIndex(t *testing.T) {
	at := atTime()
	const n = 40

	baseBodies := make(map[string]string, n)
	var baseObs []snapshot.Observation
	candBodies := make(map[string]string, n)
	var candObs []snapshot.Observation
	for i := 0; i < n; i++ {
		key := fmt.Sprintf("m%02d.example.com", i)
		before := testDoc(key, "1.0.0", false)
		after := testDoc(key, "1.0.0", true) // same key, different bytes
		baseBodies[key] = before
		candBodies[key] = after
		baseObs = append(baseObs, detailObs(key, before, at))
		candObs = append(candObs, detailObs(key, after, at))
	}
	base := testSnapshot("cap-base", snapshot.CoverageComplete, baseBodies, baseObs...)
	cand := testSnapshot("cap-cand", snapshot.CoverageComplete, candBodies, candObs...)

	if sharesPayloads(base, cand) {
		t.Fatal("complete turnover was reported as sharing payloads, so the index would be loaded for nothing")
	}

	dir := indexDir(t)
	cache, err := OpenCache(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := cache.Check(base, cand, Policy{})
	if want := reference(base, cand, Policy{}); !reflect.DeepEqual(got, want) {
		t.Fatal("skipping the index changed the report")
	}
	if cache.index.loaded {
		t.Fatal("the index was read even though no payload is shared")
	}
	if err := cache.Close(); err != nil {
		t.Fatal(err)
	}
	if matches, _ := filepath.Glob(filepath.Join(dir, "*.idx")); len(matches) != 0 {
		t.Fatalf("a useless index was written on complete turnover: %v", matches)
	}
}

// encodeIndexForTest builds a well-formed file around an arbitrary header.
func encodeIndexForTest(t *testing.T, body indexBody) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString(indexMagic)
	if err := gob.NewEncoder(&buf).Encode(body); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	buf.Write(sum[:])
	return buf.Bytes()
}
