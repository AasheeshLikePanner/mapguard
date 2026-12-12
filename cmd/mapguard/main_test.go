package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mapguard/internal/snapshot"
)

func runCLI(ctx context.Context, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(ctx, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func importCapture(t *testing.T, indexPath, dir string, plan snapshot.Plan) {
	t.Helper()
	src, err := snapshot.NewLocalSource(indexPath)
	if err != nil {
		t.Fatalf("NewLocalSource: %v", err)
	}
	if _, err := snapshot.Capture(context.Background(), src, plan, dir); err != nil {
		t.Fatalf("Capture: %v", err)
	}
}

func realIndex() string {
	return filepath.Join("..", "..", "testdata", "captured", "index.json")
}

func publishDoc(t *testing.T, dir, body string) {
	t.Helper()
	payload := []byte(body)
	sum := sha256.Sum256(payload)
	manifest := snapshot.Manifest{
		FormatVersion: snapshot.FormatVersion,
		CaptureID:     "test-" + filepath.Base(dir),
		SourceMode:    snapshot.ModeImport,
		Origin:        "synthetic",
		EngineVersion: snapshot.EngineVersion,
		Coverage: snapshot.Coverage{
			Status: snapshot.CoverageComplete,
			Maps:   []snapshot.MapCoverage{{MapKey: "m.com", Status: snapshot.MapObserved}},
		},
		Observations: []snapshot.Observation{{
			Kind: snapshot.KindMapDetail, Status: 200, MapKey: "m.com",
			File: "raw/000001.json", SHA256: hex.EncodeToString(sum[:]),
			Bytes: int64(len(payload)), SourceURL: "https://mcp.agentweb.us/api/sites/m.com",
		}},
	}
	if err := snapshot.Publish(dir, manifest, map[string][]byte{"raw/000001.json": payload}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
}

func TestCheckIdenticalSnapshotsPass(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "base")
	importCapture(t, realIndex(), dir, snapshot.Plan{})
	code, out, errOut := runCLI(context.Background(), "check", "--base", dir, "--candidate", dir)
	if code != exitPass {
		t.Fatalf("exit = %d, want 0\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "findings: 0 breaking") || !strings.Contains(out, "exit: 0") {
		t.Fatalf("unexpected report:\n%s", out)
	}
}

func TestCheckMutationExitsOneWithWitness(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	mutated := filepath.Join(t.TempDir(), "mutated")
	importCapture(t, realIndex(), base, snapshot.Plan{Protocols: true})
	importCapture(t, filepath.Join("..", "..", "testdata", "synthetic", "mutations", "index.json"), mutated, snapshot.Plan{})

	code, out, errOut := runCLI(context.Background(), "check", "--base", base, "--candidate", mutated)
	if code != exitBlocking {
		t.Fatalf("exit = %d, want 1\nstderr:\n%s", code, errOut)
	}
	for _, want := range []string{
		"BREAKING PARAM_REQUIRED_ADDED", "witness: {query: <query>}  // omits region",
		"BREAKING OUTCOME_WORSENED", "BREAKING ACTION_KIND_READ_TO_WRITE",
		"SYNTHETIC MUTATION", "coverage: 5 of 5 base maps comparable", "exit: 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("report is missing %q:\n%s", want, out)
		}
	}
}

func TestIncompleteCaptureExitsTwoWithoutRemovals(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	incomplete := filepath.Join(t.TempDir(), "incomplete")
	importCapture(t, realIndex(), base, snapshot.Plan{})
	importCapture(t, filepath.Join("..", "..", "testdata", "synthetic", "incomplete", "index.json"), incomplete, snapshot.Plan{})

	code, out, _ := runCLI(context.Background(), "check", "--base", base, "--candidate", incomplete)
	if code != exitOperational {
		t.Fatalf("exit = %d, want 2:\n%s", code, out)
	}
	if strings.Contains(out, "MAP_REMOVED") {
		t.Fatalf("an incomplete capture produced removals:\n%s", out)
	}
	if !strings.Contains(out, "MAP_ABSENCE_UNCONFIRMED") || !strings.Contains(out, "exit: 2") {
		t.Fatalf("unexpected report:\n%s", out)
	}
}

func TestConfirmedRemovalExitsOne(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	gone := filepath.Join(t.TempDir(), "gone")
	importCapture(t, realIndex(), base, snapshot.Plan{Maps: []string{"1015.com"}})
	importCapture(t, filepath.Join("..", "..", "testdata", "synthetic", "removal", "index.json"), gone,
		snapshot.Plan{Maps: []string{"1015.com"}, ConfirmRemoval: true})

	code, out, _ := runCLI(context.Background(), "check", "--base", base, "--candidate", gone)
	if code != exitBlocking {
		t.Fatalf("exit = %d, want 1:\n%s", code, out)
	}
	if !strings.Contains(out, "MAP_REMOVED") || strings.Contains(out, "unknown:") {
		t.Fatalf("unexpected report:\n%s", out)
	}
}

func TestJSONOutputIsOneParseableObject(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "base")
	importCapture(t, realIndex(), dir, snapshot.Plan{})
	code, out, errOut := runCLI(context.Background(), "audit", "--snapshot", dir, "--format", "json")
	if code != exitPass {
		t.Fatalf("exit = %d, stderr = %s", code, errOut)
	}
	var doc struct {
		FormatVersion int              `json:"format_version"`
		Command       string           `json:"command"`
		Findings      []map[string]any `json:"findings"`
		Coverage      map[string]any   `json:"coverage"`
		Exit          int              `json:"exit"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, out)
	}
	if doc.FormatVersion != 1 || doc.Command != "audit" || doc.Exit != code {
		t.Fatalf("unexpected document: %+v", doc)
	}
}

func TestStrictPromotesReviewToBlocking(t *testing.T) {
	base := filepath.Join(t.TempDir(), "base")
	cand := filepath.Join(t.TempDir(), "cand")
	publishDoc(t, base, `{"map_key":"m.com","version":"1.0.0","action_count":1,"requires_login":false,"connect_providers":[],"partial":false,"actions":[{"name":"a","kind":"read","params":[{"name":"q","required":true,"default":10}]}]}`)
	publishDoc(t, cand, `{"map_key":"m.com","version":"1.0.0","action_count":1,"requires_login":false,"connect_providers":[],"partial":false,"actions":[{"name":"a","kind":"read","params":[{"name":"q","required":true,"default":20}]}]}`)

	code, out, _ := runCLI(context.Background(), "check", "--base", base, "--candidate", cand)
	if code != exitPass {
		t.Fatalf("default change blocked without --strict: exit=%d\n%s", code, out)
	}
	if !strings.Contains(out, "REVIEW") || !strings.Contains(out, "PARAM_DEFAULT_CHANGED") {
		t.Fatalf("review finding not reported:\n%s", out)
	}
	code, out, _ = runCLI(context.Background(), "check", "--base", base, "--candidate", cand, "--strict")
	if code != exitBlocking {
		t.Fatalf("--strict did not block a REVIEW finding: exit=%d\n%s", code, out)
	}
}

func TestReplayFixturePassesOffline(t *testing.T) {
	cases := filepath.Join("..", "..", "testdata", "synthetic", "replay", "cases.json")
	code, out, errOut := runCLI(context.Background(), "replay", "--cases", cases)
	if code != exitPass {
		t.Fatalf("exit = %d\nstdout:\n%s\nstderr:\n%s", code, out, errOut)
	}
	if !strings.Contains(out, "0 failed") {
		t.Fatalf("unexpected replay report:\n%s", out)
	}
}

func TestCanceledContextExits130(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "base")
	importCapture(t, realIndex(), dir, snapshot.Plan{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	code, _, _ := runCLI(ctx, "check", "--base", dir, "--candidate", dir)
	if code != exitInterrupted {
		t.Fatalf("exit = %d, want 130", code)
	}
}

func TestOperationalErrorsStayOffStdout(t *testing.T) {
	code, out, errOut := runCLI(context.Background(), "capture", "--scan", "--out", filepath.Join(t.TempDir(), "x"))
	if code != exitOperational {
		t.Fatalf("--scan without budgets: exit = %d, want 2", code)
	}
	if out != "" {
		t.Fatalf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "max-maps") {
		t.Fatalf("stderr = %q", errOut)
	}

	code, out, errOut = runCLI(context.Background(), "nonsense")
	if code != exitOperational || out != "" || !strings.Contains(errOut, "unknown command") {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, out, errOut)
	}

	code, out, _ = runCLI(context.Background(), "capture", "--import", realIndex(), "--out", filepath.Join(t.TempDir(), "snap"))
	if code != exitPass {
		t.Fatalf("clean import exit = %d, stdout = %s", code, out)
	}
}

func TestCaptureWithNoScopeExitsTwo(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "empty")
	code, out, errOut := runCLI(context.Background(), "capture", "--out", dir)
	if code != exitOperational {
		t.Fatalf("exit = %d, want 2 (stdout=%q stderr=%q)", code, out, errOut)
	}
	if out != "" {
		t.Fatalf("stdout = %q, want empty", out)
	}
	if !strings.Contains(errOut, "nothing to capture") {
		t.Fatalf("stderr = %q", errOut)
	}
	if _, statErr := os.Lstat(dir); !os.IsNotExist(statErr) {
		t.Fatalf("a zero-scope capture published %s", dir)
	}
}

func TestCaptureRefusesToOverwriteSnapshot(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "snap")
	importCapture(t, realIndex(), dir, snapshot.Plan{})
	code, out, errOut := runCLI(context.Background(), "capture", "--import", realIndex(), "--out", dir)
	if code != exitOperational {
		t.Fatalf("exit = %d, want 2", code)
	}
	if out != "" || !strings.Contains(errOut, "already exists") {
		t.Fatalf("stdout=%q stderr=%q", out, errOut)
	}
}
