package snapshot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mapguard/internal/snapshot"
)

func fixedNow() time.Time { return time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC) }

func noSleep(context.Context, time.Duration) error { return nil }

func detailJSON(key, version string) string {
	return fmt.Sprintf(`{"map_key":%q,"host":"example.com","name":"Example","category":null,"category_label":null,"letter":"E","region":null,"version":%q,"action_count":1,"requires_login":false,"connect_providers":[],"partial":false,"actions":[{"name":"read_thing","kind":"read","description":"reads","params":[]}]}`, key, version)
}

func newSource(origin string) *snapshot.HTTPSource {
	src := snapshot.NewHTTPSource()
	src.APIOrigin = origin
	src.Every = 0
	src.Sleep = noSleep
	src.Now = fixedNow
	return src
}

func plan(maps ...string) snapshot.Plan {
	return snapshot.Plan{Maps: maps, Now: fixedNow, Sleep: noSleep, Deadline: 10 * time.Second}
}

func TestCapturePublishLoadRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, detailJSON("example.com", "1.0.0"))
	}))
	defer srv.Close()

	dir := filepath.Join(t.TempDir(), "snap")
	manifest, err := snapshot.Capture(context.Background(), newSource(srv.URL), plan("example.com"), dir)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.Coverage.Status != snapshot.CoverageComplete {
		t.Fatalf("coverage = %q (%s)", manifest.Coverage.Status, manifest.Coverage.Reason)
	}
	if len(manifest.Observations) != 1 || manifest.Observations[0].File != "raw/000001.json" {
		t.Fatalf("unexpected observations: %+v", manifest.Observations)
	}
	loaded, err := snapshot.Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.Manifest.CaptureID != manifest.CaptureID {
		t.Fatalf("capture id %q != %q", loaded.Manifest.CaptureID, manifest.CaptureID)
	}
	got := string(loaded.Payload(loaded.Manifest.Observations[0]))
	if got != detailJSON("example.com", "1.0.0") {
		t.Fatalf("payload not preserved: %q", got)
	}
}

func TestMapKeyEscaping(t *testing.T) {
	cases := []struct {
		key      string
		wantPath string
	}{
		{"asos.com", "/api/sites/asos.com"},
		{"ikea.com/de/de", "/api/sites/ikea.com%2Fde%2Fde"},
		{"shop.example/a b", "/api/sites/shop.example%2Fa%20b"},
		{"example.com/x#y", "/api/sites/example.com%2Fx%23y"},
		{"example.com/100%", "/api/sites/example.com%2F100%25"},
		{"example.com/q?x", "/api/sites/example.com%2Fq%3Fx"},
		{"example.com/ünïcode", "/api/sites/example.com%2F%C3%BCn%C3%AFcode"},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			var got string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.EscapedPath()
				io.WriteString(w, detailJSON(tc.key, "0.1.0"))
			}))
			defer srv.Close()
			dir := filepath.Join(t.TempDir(), "snap")
			manifest, err := snapshot.Capture(context.Background(), newSource(srv.URL), plan(tc.key), dir)
			if err != nil {
				t.Fatalf("Capture(%q): %v", tc.key, err)
			}
			if got != tc.wantPath {
				t.Fatalf("request path = %q, want %q", got, tc.wantPath)
			}
			if manifest.Scope.Maps[0] != tc.key {
				t.Fatalf("scope key %q != %q", manifest.Scope.Maps[0], tc.key)
			}
		})
	}
}

func TestUnsafeMapKeysRejected(t *testing.T) {
	bad := []string{"", " padded.com", "trailing.com ", "/leading.com", "line\nbreak.com", strings.Repeat("a", 256)}
	src := newSource("http://127.0.0.1:1")
	for i, key := range bad {
		// Name subtests by index: a 256-byte key in the subtest name would push
		// t.TempDir() past the filesystem's filename limit.
		t.Run(fmt.Sprintf("case%d", i), func(t *testing.T) {
			_, err := snapshot.Capture(context.Background(), src, plan(key), filepath.Join(t.TempDir(), "snap"))
			if err == nil {
				t.Fatalf("Capture accepted unsafe key %q", key)
			}
		})
	}
}

func TestPaginationAndNullCursor(t *testing.T) {
	var mu sync.Mutex
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/sites/") {
			io.WriteString(w, detailJSON(strings.TrimPrefix(r.URL.Path, "/api/sites/"), "1.0.0"))
			return
		}
		mu.Lock()
		pages++
		mu.Unlock()
		if r.URL.Query().Get("cursor") == "" {
			io.WriteString(w, `{"total":2,"count":1,"next_cursor":"C1","maps":[{"map_key":"a.com"}]}`)
			return
		}
		io.WriteString(w, `{"total":2,"count":1,"next_cursor":null,"maps":[{"map_key":"b.com"}]}`)
	}))
	defer srv.Close()

	p := plan()
	p.Scan = true
	p.MaxMaps = 10
	p.Limit = 2
	p.Deadline = 10 * time.Second
	manifest, err := snapshot.Capture(context.Background(), newSource(srv.URL), p, filepath.Join(t.TempDir(), "snap"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.Coverage.Status != snapshot.CoverageComplete {
		t.Fatalf("coverage = %q (%s)", manifest.Coverage.Status, manifest.Coverage.Reason)
	}
	if len(manifest.Scope.Maps) != 2 || pages != 2 {
		t.Fatalf("scope=%v pages=%d", manifest.Scope.Maps, pages)
	}
}

func TestRepeatedCursorStopsScan(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/sites/") {
			io.WriteString(w, detailJSON(strings.TrimPrefix(r.URL.Path, "/api/sites/"), "1.0.0"))
			return
		}
		io.WriteString(w, `{"total":9,"count":1,"next_cursor":"SAME","maps":[{"map_key":"a.com"}]}`)
	}))
	defer srv.Close()

	p := plan()
	p.Scan = true
	p.MaxMaps = 10
	p.Limit = 1
	manifest, err := snapshot.Capture(context.Background(), newSource(srv.URL), p, filepath.Join(t.TempDir(), "snap"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.Coverage.Status != snapshot.CoverageIncomplete {
		t.Fatalf("coverage = %q, want incomplete", manifest.Coverage.Status)
	}
	if !strings.Contains(strings.Join(manifest.Coverage.Anomalies, ";"), "repeated cursor") {
		t.Fatalf("anomalies = %v", manifest.Coverage.Anomalies)
	}
}

func TestRetryThenSuccess(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, detailJSON("example.com", "1.0.0"))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	manifest, err := snapshot.Capture(context.Background(), src, plan("example.com"), filepath.Join(t.TempDir(), "snap"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if hits != 2 || manifest.Observations[0].Attempts != 2 {
		t.Fatalf("hits=%d attempts=%d", hits, manifest.Observations[0].Attempts)
	}
}

func TestRetryExhaustionIsIncomplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	manifest, err := snapshot.Capture(context.Background(), newSource(srv.URL), plan("example.com"), filepath.Join(t.TempDir(), "snap"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.Coverage.Status != snapshot.CoverageIncomplete {
		t.Fatalf("coverage = %q, want incomplete", manifest.Coverage.Status)
	}
	if manifest.Coverage.Maps[0].Status != snapshot.MapMissing {
		t.Fatalf("map status = %q", manifest.Coverage.Maps[0].Status)
	}
}

func TestOversizeBodyRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, detailJSON("example.com", "1.0.0"))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	src.BodyLimit = 16
	manifest, err := snapshot.Capture(context.Background(), src, plan("example.com"), filepath.Join(t.TempDir(), "snap"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.Coverage.Status != snapshot.CoverageIncomplete ||
		!strings.Contains(manifest.Coverage.Reason, "exceeds") {
		t.Fatalf("coverage = %q reason = %q", manifest.Coverage.Status, manifest.Coverage.Reason)
	}
}

func TestRedirectRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
	}))
	defer srv.Close()

	manifest, err := snapshot.Capture(context.Background(), newSource(srv.URL), plan("example.com"), filepath.Join(t.TempDir(), "snap"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.Coverage.Status != snapshot.CoverageIncomplete ||
		!strings.Contains(manifest.Coverage.Reason, "302") {
		t.Fatalf("coverage = %q reason = %q", manifest.Coverage.Status, manifest.Coverage.Reason)
	}
}

func TestRetryAfterHonored(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		io.WriteString(w, detailJSON("example.com", "1.0.0"))
	}))
	defer srv.Close()

	src := newSource(srv.URL)
	var slept []time.Duration
	src.Sleep = func(_ context.Context, d time.Duration) error {
		slept = append(slept, d)
		return nil
	}
	p := plan("example.com")
	p.Sleep = noSleep
	if _, err := snapshot.Capture(context.Background(), src, p, filepath.Join(t.TempDir(), "snap")); err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if len(slept) == 0 || slept[len(slept)-1] < 2*time.Second {
		t.Fatalf("slept = %v, want a 2s Retry-After wait", slept)
	}
}

// TestEmptyScopePublishesNothing guards the worst failure mode: a capture that
// was asked for nothing must never publish a "complete" snapshot with no maps.
func TestEmptyScopePublishesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "empty")
	_, err := snapshot.Capture(context.Background(), newSource("http://127.0.0.1:1"), snapshot.Plan{Now: fixedNow, Sleep: noSleep}, dir)
	if err == nil {
		t.Fatal("Capture accepted a plan with no maps, no scan, no protocols and no import")
	}
	if _, statErr := os.Lstat(dir); !os.IsNotExist(statErr) {
		t.Fatalf("an empty-scope capture published %s", dir)
	}
}

func TestImportRealCapture(t *testing.T) {
	index := filepath.Join("..", "..", "testdata", "captured", "index.json")
	src, err := snapshot.NewLocalSource(index)
	if err != nil {
		t.Fatalf("NewLocalSource: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "imported")
	manifest, err := snapshot.Capture(context.Background(), src, snapshot.Plan{Now: fixedNow, Sleep: noSleep}, dir)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.SourceMode != snapshot.ModeImport || manifest.Origin != "live" {
		t.Fatalf("provenance = %q/%q", manifest.SourceMode, manifest.Origin)
	}
	if manifest.Coverage.Status != snapshot.CoverageComplete {
		t.Fatalf("coverage = %q (%s)", manifest.Coverage.Status, manifest.Coverage.Reason)
	}
	if len(manifest.Scope.Maps) != 5 {
		t.Fatalf("scope = %v, want the five observed maps", manifest.Scope.Maps)
	}
	for _, cov := range manifest.Coverage.Maps {
		if cov.Status != snapshot.MapObserved {
			t.Fatalf("map %q = %q", cov.MapKey, cov.Status)
		}
	}
	loaded, err := snapshot.Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	found := false
	for _, obs := range loaded.Manifest.Observations {
		if obs.MapKey == "asos.com" {
			found = strings.Contains(string(loaded.Payload(obs)), `"map_key":"asos.com"`)
		}
	}
	if !found {
		t.Fatal("asos.com payload was not preserved verbatim")
	}
}

func TestImportRejectsUnknownRequest(t *testing.T) {
	src, err := snapshot.NewLocalSource(filepath.Join("..", "..", "testdata", "captured", "index.json"))
	if err != nil {
		t.Fatalf("NewLocalSource: %v", err)
	}
	if _, err := src.Fetch(context.Background(), snapshot.Request{Kind: snapshot.KindMapDetail, MapKey: "not-in-index.example"}); err == nil {
		t.Fatal("import invented an observation it never recorded")
	}
}

func TestConfirmedRemovalNeedsTwoObservations(t *testing.T) {
	src, err := snapshot.NewLocalSource(filepath.Join("..", "..", "testdata", "synthetic", "removal", "index.json"))
	if err != nil {
		t.Fatalf("NewLocalSource: %v", err)
	}
	p := snapshot.Plan{Maps: []string{"1015.com"}, ConfirmRemoval: true, RemovalWait: 0, Now: fixedNow, Sleep: noSleep}
	manifest, err := snapshot.Capture(context.Background(), src, p, filepath.Join(t.TempDir(), "gone"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.Coverage.Status != snapshot.CoverageComplete {
		t.Fatalf("coverage = %q (%s)", manifest.Coverage.Status, manifest.Coverage.Reason)
	}
	cov := manifest.Coverage.Maps[0]
	if cov.Status != snapshot.MapAbsentConfirmed || cov.Absence != 2 {
		t.Fatalf("map coverage = %+v", cov)
	}
	if len(manifest.Observations) != 2 {
		t.Fatalf("observations = %d, want 2", len(manifest.Observations))
	}
}

func TestImportPreservesRecordedAbsence(t *testing.T) {
	src, err := snapshot.NewLocalSource(filepath.Join("..", "..", "testdata", "synthetic", "incomplete", "index.json"))
	if err != nil {
		t.Fatalf("NewLocalSource: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "incomplete")
	manifest, err := snapshot.Capture(context.Background(), src, snapshot.Plan{Now: fixedNow, Sleep: noSleep}, dir)
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	// The observed map is the scope; the recorded 404 is evidence, not a scope
	// entry, so it must not make the capture itself inconclusive.
	if manifest.Coverage.Status != snapshot.CoverageComplete {
		t.Fatalf("coverage = %q (%s)", manifest.Coverage.Status, manifest.Coverage.Reason)
	}
	if len(manifest.Scope.Maps) != 1 || manifest.Scope.Maps[0] != "asos.com" {
		t.Fatalf("scope = %v", manifest.Scope.Maps)
	}
	var absent *snapshot.Observation
	for i := range manifest.Observations {
		if manifest.Observations[i].Status == 404 {
			absent = &manifest.Observations[i]
		}
	}
	if absent == nil {
		t.Fatal("the recorded 404 was dropped, so absence would be reported as 'no evidence'")
	}
	if absent.MapKey != "1015.com" {
		t.Fatalf("absent key = %q", absent.MapKey)
	}
	loaded, err := snapshot.Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.Payload(*absent)) == 0 {
		t.Fatal("the 404 payload was not published")
	}
}

func TestCancellationPublishesIncomplete(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	defer close(release)

	p := plan("example.com")
	p.Deadline = 100 * time.Millisecond
	manifest, err := snapshot.Capture(context.Background(), newSource(srv.URL), p, filepath.Join(t.TempDir(), "snap"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if manifest.Coverage.Status != snapshot.CoverageIncomplete {
		t.Fatalf("coverage = %q, want incomplete", manifest.Coverage.Status)
	}
	if !strings.Contains(manifest.Coverage.Reason, "deadline") && !strings.Contains(manifest.Coverage.Reason, "canceled") {
		t.Fatalf("reason = %q", manifest.Coverage.Reason)
	}
}

func publishOnce(t *testing.T, dir string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, detailJSON("example.com", "1.0.0"))
	}))
	defer srv.Close()
	if _, err := snapshot.Capture(context.Background(), newSource(srv.URL), plan("example.com"), dir); err != nil {
		t.Fatalf("Capture: %v", err)
	}
}

func TestPublishRefusesOverwrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snap")
	publishOnce(t, dir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, detailJSON("example.com", "2.0.0"))
	}))
	defer srv.Close()
	_, err := snapshot.Capture(context.Background(), newSource(srv.URL), plan("example.com"), dir)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want an immutability refusal", err)
	}
}

func TestLoadRejectsCorruption(t *testing.T) {
	t.Run("tampered raw", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "snap")
		publishOnce(t, dir)
		if err := os.WriteFile(filepath.Join(dir, "raw", "000001.json"), []byte(`{"map_key":"evil"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Load(dir); err == nil {
			t.Fatal("Load accepted a snapshot whose bytes no longer match the manifest")
		}
	})
	t.Run("future format", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "snap")
		publishOnce(t, dir)
		manifestPath := filepath.Join(dir, "manifest.json")
		blob, err := os.ReadFile(manifestPath)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(blob, &doc); err != nil {
			t.Fatal(err)
		}
		doc["format_version"] = 99
		blob, _ = json.Marshal(doc)
		if err := os.WriteFile(manifestPath, blob, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Load(dir); err == nil || !strings.Contains(err.Error(), "format version") {
			t.Fatalf("err = %v, want a format refusal", err)
		}
	})
	t.Run("symlinked raw", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "snap")
		publishOnce(t, dir)
		raw := filepath.Join(dir, "raw", "000001.json")
		target := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(target, []byte(detailJSON("example.com", "1.0.0")), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(raw); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, raw); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := snapshot.Load(dir); err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Fatalf("err = %v, want a symlink refusal", err)
		}
	})
}

func TestPublishRejectsTraversal(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snap")
	manifest := snapshot.Manifest{
		FormatVersion: snapshot.FormatVersion,
		CaptureID:     "x",
		Coverage:      snapshot.Coverage{Status: snapshot.CoverageComplete},
		Observations: []snapshot.Observation{{
			Kind: snapshot.KindMapDetail, Status: 200, File: "../escape.json",
		}},
	}
	err := snapshot.Publish(dir, manifest, map[string][]byte{"../escape.json": []byte("{}")})
	if err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("err = %v, want a traversal refusal", err)
	}
}

func TestValidateJSONRejectsDuplicatesAndDepth(t *testing.T) {
	if err := snapshot.ValidateJSON([]byte(`{"a":1,"a":2}`), 8); err == nil {
		t.Fatal("duplicate object key accepted")
	}
	deep := strings.Repeat(`{"a":`, 5) + "1" + strings.Repeat("}", 5)
	if err := snapshot.ValidateJSON([]byte(deep), 3); err == nil {
		t.Fatal("oversized nesting accepted")
	}
	if err := snapshot.ValidateJSON([]byte(`{"a":1} {"b":2}`), 8); err == nil {
		t.Fatal("two JSON documents accepted as one")
	}
	if err := snapshot.ValidateJSON([]byte(`not json`), 8); err == nil {
		t.Fatal("invalid JSON accepted")
	}
	if err := snapshot.ValidateJSON([]byte(`{"a":[1,{"b":null}]}`), 8); err != nil {
		t.Fatalf("valid JSON rejected: %v", err)
	}
}

func FuzzValidateJSON(f *testing.F) {
	seeds := []string{`{}`, `[]`, `{"a":1}`, `{"a":{"b":[1,2,3]}}`, `null`, `"x"`, `{"a":1,"a":2}`,
		``, `{`, `}`, `[[[[`, "\x00", strings.Repeat("[", 10000)}
	for _, seed := range seeds {
		f.Add(seed, 8)
	}
	f.Fuzz(func(t *testing.T, doc string, depth int) {
		if depth < 1 || depth > 64 {
			depth = 8
		}
		_ = snapshot.ValidateJSON([]byte(doc), depth)
	})
}

func oneObsManifest(file string) snapshot.Manifest {
	return snapshot.Manifest{
		FormatVersion: snapshot.FormatVersion,
		CaptureID:     "cap-test",
		SourceMode:    snapshot.ModeImport,
		EngineVersion: snapshot.EngineVersion,
		Coverage:      snapshot.Coverage{Status: snapshot.CoverageComplete},
		Observations: []snapshot.Observation{{
			Kind: snapshot.KindMapDetail, Status: 200, MapKey: "a.example",
			FetchedAt: fixedNow(), File: file,
		}},
	}
}

func TestLoadRejectsSymlinkIndirection(t *testing.T) {
	build := func(t *testing.T) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "snap")
		if err := snapshot.Publish(dir, oneObsManifest("raw/a.json"), map[string][]byte{"raw/a.json": []byte(`{"ok":true}`)}); err != nil {
			t.Fatalf("Publish: %v", err)
		}
		return dir
	}

	t.Run("manifest", func(t *testing.T) {
		dir := build(t)
		target := filepath.Join(t.TempDir(), "manifest-elsewhere.json")
		if err := os.Rename(filepath.Join(dir, "manifest.json"), target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "manifest.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Load(dir); err == nil {
			t.Fatal("Load followed a symlinked manifest.json")
		}
	})

	t.Run("raw directory", func(t *testing.T) {
		dir := build(t)
		outside := filepath.Join(t.TempDir(), "raw-outside")
		if err := os.Rename(filepath.Join(dir, "raw"), outside); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "raw")); err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Load(dir); err == nil {
			t.Fatal("Load followed a symlinked raw/ directory into another tree")
		}
	})
}

func TestPublishRejectsNestedRawPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snap")
	err := snapshot.Publish(dir, oneObsManifest("raw/sub/a.json"), map[string][]byte{"raw/sub/a.json": []byte(`{}`)})
	if err == nil {
		t.Fatal("Publish accepted a nested raw path, which leaves an intermediate directory to be symlinked")
	}
	if _, statErr := os.Lstat(dir); !os.IsNotExist(statErr) {
		t.Fatal("a rejected snapshot was still published")
	}
}

func TestRemovalConfirmationRequiresSeparation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not_found"}`))
	}))
	defer srv.Close()

	p := plan("gone.example")
	p.ConfirmRemoval = true
	p.RemovalWait = 0
	manifest, err := snapshot.Capture(context.Background(), newSource(srv.URL), p, filepath.Join(t.TempDir(), "snap"))
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	if len(manifest.Observations) != 2 {
		t.Fatalf("observations = %d, want the re-GET to have happened", len(manifest.Observations))
	}
	cov := manifest.Coverage.Maps[0]
	if cov.Status != snapshot.MapAbsentUnconfirmed {
		t.Fatalf("status = %q, want %q: two 404s sharing one instant are one cached response", cov.Status, snapshot.MapAbsentUnconfirmed)
	}
}
